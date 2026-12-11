package analyze

// MongoDB stamps every structured line with an id that does not change when the words do. The
// words have changed before — a state transition has been logged under three different sentences —
// and a reading built on them alone goes quiet without saying so, which is the one failure a log
// reader must not have.
//
// Every id here was read either in `mongodb/mongo` at the call site that writes it, named in the
// comment, or in a real customer log beside the message it carried, and most in both. An id taken
// from anywhere else is worse than no id: `4615652` is "Starting an election", and a table that
// had it as "not starting an election" stopped counting elections on a real bundle while
// reporting a number as if it had counted them.
const (
	// Process lifecycle.
	idStarting        = 4615611 // "MongoDB starting", db/mongod_main.cpp
	idProcessDetails  = 20721   // "Process Details", seen in real logs
	idBuildInfo       = 23403   // "Build Info", seen in real logs
	idCommandLine     = 21951   // "Options set by command line", seen in real logs
	idShuttingDown    = 23138   // "Shutting down", util/exit.cpp
	idNowExiting      = 20565   // "Now exiting", db/mongod_main.cpp
	idUncleanShutdown = 22271   // "Detected unclean shutdown - Lock file is not empty", storage/storage_engine_lock_file.cpp

	// Replication membership and state.
	idStateTransition = 21358 // "Replica set state transition", seen in real logs
	idMemberNewState  = 21215 // "Member is in new state", repl/member_data.cpp and real logs
	idMemberStateDown = 21216 // "Member is now in state DOWN", seen in real logs
	idConfigInUse     = 21392 // "New replica set config in use", repl/replication_coordinator_impl.cpp
	idFoundSelf       = 21393 // "Found self in config", the same file
	idMemberOfSet     = 20722 // "Node is a member of a replica set", seen in real logs

	// Elections. The start of one is logged under the reason for it, so all five are starts; the
	// dry run and its result are phases of the same election and are not counted again.
	idElectionTimeout       = 4615652 // "Starting an election, since we've seen no PRIMARY in election timeout period", repl/replication_coordinator_impl_heartbeat.cpp
	idElectionPriority      = 4615660 // "Starting an election for a priority takeover", the same file
	idElectionStepUp        = 4615661 // "Starting an election due to step up request", the same file
	idElectionCatchup       = 4615662 // "Starting an election for a catchup takeover", the same file
	idElectionSingleNode    = 4615663 // "Starting an election due to single node replica set prompt election", the same file
	idDryRunElection        = 21438   // "Conducting a dry run election to see if we could be elected", repl/replication_coordinator_impl_elect_v1.cpp
	idDryRunElectionSucceed = 21444   // "Dry election run succeeded, running for election", the same file
	idElectionSucceeded     = 21450   // "Election succeeded, assuming primary role", the same file and real logs
	idElectionLost          = 21434   // "Lost election", the same file

	// Connections, authentication and the client's own description.
	idConnectionAccept = 22943   // "Connection accepted", transport/session_manager_common.cpp and real logs
	idConnectionEnded  = 22944   // "Connection ended", the same file and real logs
	idConnRefused      = 22942   // "Connection refused because there are too many open connections", the same file
	idClientMetadata   = 51800   // "client metadata", rpc/metadata/client_metadata.cpp and real logs
	idAuthSucceeded    = 5286306 // "Successfully authenticated", db/auth/authentication_session.cpp and real logs
	idAuthFailedModern = 5286307 // "Failed to authenticate", the same file
	idAuthFailed       = 20249   // "Authentication failed", before 5.0 replaced it with 5286307

	idSlowQuery = 51803 // "Slow query", seen in real logs
)

// electionStartIDs are the five reasons an election begins, each logged under its own id.
var electionStartIDs = map[int]bool{
	idElectionTimeout: true, idElectionPriority: true, idElectionStepUp: true,
	idElectionCatchup: true, idElectionSingleNode: true,
}

// electionPhaseIDs are lines inside an election that are not the start of one. They are named so
// that the text branches below them cannot read them as a second election.
var electionPhaseIDs = map[int]bool{idDryRunElection: true, idDryRunElectionSucceed: true}

// clusterEventIDs are the ids package Cluster reads, so a line whose words no longer match is
// still looked at.
var clusterEventIDs = map[int]bool{
	idShuttingDown: true, idNowExiting: true, idStarting: true, idProcessDetails: true,
	idFoundSelf: true, idConfigInUse: true, idMemberOfSet: true, idMemberNewState: true,
	idMemberStateDown: true, idStateTransition: true, idElectionSucceeded: true,
	idElectionLost: true, idDryRunElection: true, idDryRunElectionSucceed: true,
	idElectionTimeout: true, idElectionPriority: true, idElectionStepUp: true,
	idElectionCatchup: true, idElectionSingleNode: true,
}
