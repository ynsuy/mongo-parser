package analyze

import (
	"encoding/json"
	"strings"
	"testing"
)

// The structure is what a shape is; the values in it are not.
func TestCommandShapeKeepsStructureAndDropsValues(t *testing.T) {
	shape := func(command string) string {
		out, ok := CommandShape(json.RawMessage(command))
		if !ok {
			t.Fatalf("could not read %s", command)
		}
		return out
	}
	same := shape(`{"find":"items","filter":{"status":"new","age":{"$gt":30}},"sort":{"created":-1}}`)
	if other := shape(`{"find":"items","filter":{"status":"old","age":{"$gt":99}},"sort":{"created":-1}}`); other != same {
		t.Errorf("two executions of one query are one shape:\n%s\n%s", same, other)
	}
	if other := shape(`{"find":"items","filter":{"status":"new","age":{"$lt":30}},"sort":{"created":-1}}`); other == same {
		t.Error("a different operator is a different shape")
	}
	if other := shape(`{"find":"items","filter":{"status":"new","age":{"$gt":30}},"sort":{"created":1}}`); other == same {
		t.Error("the sort direction is structure and must separate the shapes")
	}
	for _, text := range []string{"status", "created", "$gt", "find", "sort"} {
		if !strings.Contains(same, text) {
			t.Errorf("%s is structure and should be kept: %s", text, same)
		}
	}
	for _, text := range []string{"new", "items", "30"} {
		if strings.Contains(same, text) && text != "items" {
			t.Errorf("%s is data and should not be kept: %s", text, same)
		}
	}
}

// A list of values is the same query however many values are in it, and the session and cluster
// time that travel with every command say nothing about which query it was.
func TestCommandShapeCollapsesListsAndDropsTheSession(t *testing.T) {
	short, ok := CommandShape(json.RawMessage(`{"find":"items","filter":{"_id":{"$in":[1,2]}},"lsid":{"id":{"$uuid":"x"}},"$clusterTime":{"clusterTime":{"$timestamp":{"t":1,"i":1}}}}`))
	if !ok {
		t.Fatal("unreadable")
	}
	long, _ := CommandShape(json.RawMessage(`{"find":"items","filter":{"_id":{"$in":[1,2,3,4,5,6,7,8,9]}}}`))
	if short != long {
		t.Errorf("an $in of two and an $in of nine are one shape:\n%s\n%s", short, long)
	}
}
