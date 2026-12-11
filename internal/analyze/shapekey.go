package analyze

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
)

// A slow line names its query shape when the server computed one: queryShapeHash on 8.0,
// planCacheShapeHash on 7.0, queryHash before that. Many lines carry none — a write statement, an
// older server, a command the planner never saw — and until something else identified them they
// were counted together with every other operation of the same namespace, operation and plan. One
// line of a collection scan on orders is then indistinguishable from another that scans it with a
// completely different filter, and the table says there is one shape where there are twenty.
//
// commandShape is what those lines are grouped by instead: the command document with every value
// replaced by what kind of value it was. Field paths, operators, command names, stage names, sort
// directions and projections are structure and stay; strings, numbers, dates and object ids are
// the data a shape is the same without. Nothing of the customer's data is kept, and nothing of it
// is printed: what the shape becomes is a hash of this rendering.

const (
	shapeMaxDepth   = 32
	shapeMaxKeys    = 1000
	shapeMaxArray   = 100
	shapeMaxLength  = 1 << 20
	shapeHashLength = 8
)

// volatile keys are the ones that differ from one execution to the next, or that say nothing about
// the shape: the session, the cluster time, the client. Their presence is constant, so dropping
// them only shortens the rendering.
var volatileKeys = map[string]bool{
	"lsid": true, "txnNumber": true, "txnRetryCounter": true, "clientOperationKey": true,
	"$clusterTime": true, "$client": true, "$configTime": true, "$topologyTime": true,
	"$audit": true, "$db": true, "comment": true,
}

// literalKeys are the ones whose values are structure rather than data: a sort direction, a
// projection, an index key pattern. They are kept as they were written.
var literalKeys = map[string]bool{"sort": true, "projection": true, "key": true}

// extendedTypes maps MongoDB's extended-JSON wrappers to the marker for that kind of value.
var extendedTypes = map[string]string{
	"$date": "?date", "$oid": "?oid", "$binary": "?binary", "$timestamp": "?timestamp",
	"$numberLong": "?number", "$numberInt": "?number", "$numberDouble": "?number",
	"$numberDecimal": "?number", "$regularExpression": "?regex", "$regex": "?regex",
	"$uuid": "?uuid", "$minKey": "?minKey", "$maxKey": "?maxKey", "$code": "?code",
	"$ref": "?ref", "$undefined": "?undefined", "$symbol": "?string",
}

// CommandShape renders one command document as its structure alone. ok is false when the document
// is not readable as JSON, or is past the limits above, in which case nothing is grouped by it.
func CommandShape(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || len(raw) > shapeMaxLength {
		return "", false
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false
	}
	var b strings.Builder
	if !shapeOf(&b, value, "", 0) {
		return "", false
	}
	if b.Len() > shapeMaxLength {
		return "", false
	}
	return b.String(), true
}

// shapeKey is CommandShape as a short hash, which is what a shape is identified by. Rendering it
// in full would print the command's own field names into every table that names a shape.
func shapeKey(raw json.RawMessage) (string, bool) {
	shape, ok := CommandShape(raw)
	if !ok {
		return "", false
	}
	sum := sha256.Sum256([]byte(shape))
	return hex.EncodeToString(sum[:])[:shapeHashLength], true
}

// shapeOf writes one value's structure. key is the field it was found under, which decides whether
// the value is structure to keep or data to replace.
func shapeOf(b *strings.Builder, value any, key string, depth int) bool {
	if depth > shapeMaxDepth {
		b.WriteString("?deep")
		return true
	}
	switch v := value.(type) {
	case map[string]any:
		if marker, found := extendedType(v); found {
			b.WriteString(marker)
			return true
		}
		return objectShape(b, v, key, depth)
	case []any:
		return arrayShape(b, v, key, depth)
	case string:
		if literalKeys[key] {
			b.WriteString(strconv.Quote(v))
			return true
		}
		b.WriteString("?string")
	case float64:
		if literalKeys[key] {
			b.WriteString(strconv.FormatFloat(v, 'g', -1, 64))
			return true
		}
		b.WriteString("?number")
	case bool:
		b.WriteString("?bool")
	case nil:
		b.WriteString("?null")
	default:
		b.WriteString("?value")
	}
	return true
}

// extendedType reads a one-field wrapper as the kind of value it stands for: {"$date": ...} is a
// date, not an object with a field called $date.
func extendedType(v map[string]any) (string, bool) {
	if len(v) == 0 || len(v) > 2 {
		return "", false
	}
	for name := range v {
		if marker, known := extendedTypes[name]; known {
			return marker, true
		}
	}
	return "", false
}

func objectShape(b *strings.Builder, v map[string]any, key string, depth int) bool {
	keys := make([]string, 0, len(v))
	for name := range v {
		if depth == 0 && volatileKeys[name] {
			continue
		}
		keys = append(keys, name)
	}
	sort.Strings(keys)
	cut := false
	if len(keys) > shapeMaxKeys {
		keys, cut = keys[:shapeMaxKeys], true
	}
	b.WriteString("{")
	for i, name := range keys {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(name)
		b.WriteString(":")
		// A field under sort or projection keeps its value; so does every field below it, because
		// a projection's structure runs the whole way down.
		under := key
		if literalKeys[name] {
			under = name
		}
		if !shapeOf(b, v[name], under, depth+1) {
			return false
		}
	}
	if cut {
		b.WriteString(",…")
	}
	b.WriteString("}")
	return b.Len() <= shapeMaxLength
}

// arrayShape writes an array's elements, and writes one when they all come to the same thing: the
// shape of a filter with three values in an $in is the shape of the same filter with three
// hundred, and counting them would make a shape of every length the query was ever called with.
func arrayShape(b *strings.Builder, v []any, key string, depth int) bool {
	rendered := make([]string, 0, len(v))
	for i, element := range v {
		if i >= shapeMaxArray {
			break
		}
		var each strings.Builder
		if !shapeOf(&each, element, key, depth+1) {
			return false
		}
		rendered = append(rendered, each.String())
	}
	same := true
	for _, each := range rendered {
		if each != rendered[0] {
			same = false
			break
		}
	}
	if same && len(rendered) > 1 {
		rendered = rendered[:1]
	}
	b.WriteString("[")
	b.WriteString(strings.Join(rendered, ","))
	if len(v) > shapeMaxArray {
		b.WriteString(",…")
	}
	b.WriteString("]")
	return b.Len() <= shapeMaxLength
}
