package main

const (
	recordedStop = "stop"
	recordedBack = "back"
)

type recordedKind struct {
	Key        string
	Phases     []string
	Source     string
	Msgs       []string
	Prefix     string
	Probes     []string
	Program    string
	Where      map[string]string
	Fields     []string
	Name       string
	Words      string
	Code       string
	Open       string
	AlsoBefore string
}

var recordedBoth = []string{recordedStop, recordedBack}

var recordedKinds = []recordedKind{
	{Key: "lost-connection", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"NATS connection lost", "envoy nats disconnected"}, Fields: []string{"name:first"}, Code: "msg"},
	{Key: "reconnect-failed", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"envoy nats reconnect attempt failed"}, Fields: []string{"name:first"}, Code: "msg"},
	{Key: "not-reconnected", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"NATS has not reconnected"}, Fields: []string{"downtime"}, Code: "msg"},
	{Key: "client-errors", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"envoy nats async error"}, Fields: []string{"name:first"}, Code: "msg"},
	{Key: "rate-buffered", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"github rate messages buffered until their reader reads them"}, Code: "msg"},
	{Key: "outbox-paused", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"dispatch outbox: released the publisher hold"}, Where: map[string]string{"reason": "NATS lost"}, Code: "msg"},
	{Key: "ci-intake-failed", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"dispatch ci intake: fetch", "dispatch ci intake: check the durable and the stream", "dispatch ci intake: bind the durable"}, Fields: []string{"durable"}, Code: "msg"},
	{Key: "ci-intake-retried", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"dispatch ci intake: took the hold"}, Fields: []string{"durable"}, Code: "msg", AlsoBefore: "It logged {before} such lines from its start to T0, before NATS stopped."},
	{Key: "merge-state-skipped", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"merge state pass skipped: the bucket is not bound"}, Code: "msg"},
	{Key: "redelivery-sweep-failed", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"webhook redelivery sweep failed"}, Fields: []string{"app_calls"}, Code: "msg"},
	{Key: "ci-reconcile-no-writer", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"ci reconcile pass bound no CI record writer"}, Code: "msg"},
	{Key: "private-projects-wait", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"dispatch: the private-projects bucket waits for NATS to connect"}, Code: "msg"},
	{Key: "intake-sweep-failed", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"intake: the failure sweep could not read a consumer's ack floor"}, Fields: []string{"consumer"}, Code: "msg"},
	{Key: "registry-write-failed", Phases: recordedBoth, Source: "log", Msgs: []string{"the Envoy listener failed an agent registry write; trying again", "legion daemon could not write to the agent registry; trying again"}, Fields: []string{"route", "status"}, Code: "msg"},
	{Key: "outbox-row-failed", Phases: recordedBoth, Source: "log", Msgs: []string{"outbox row failed"}, Fields: []string{"row", "kind"}, Code: "msg"},
	{Key: "self-health-failed", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"self-health probe failed"}, Fields: []string{"consecutive", "threshold"}, Code: "msg"},
	{Key: "merge-state-publish-failed", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"merge state publish pass failed"}, Code: "msg"},
	{Key: "merge-state-scan-failed", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"merge state subscriber scan failed"}, Code: "msg"},
	{Key: "session-relay-read-failed", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"session relay could not read whether the delivery of the frame it paused on still stands"}, Code: "msg"},
	{Key: "ci-repairs-failed", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"listener ci repairs: a pull of the durable failed; it is bound again", "listener ci repairs: the durable was not bound; it is tried again"}, Fields: []string{"durable"}, Code: "msg"},
	{Key: "private-projects-unread", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"listener could not read the private projects", "listener holds no list of private projects it may act on"}, Fields: []string{"bucket"}, Code: "msg"},
	{Key: "kv-buckets-unread", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"listener could not read whether its KV buckets exist; it keeps what it last read"}, Code: "msg"},
	{Key: "session-reaper-failed", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"session reaper could not settle the session bucket's maximum age"}, Code: "msg"},
	{Key: "presence-observer-failed", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"presence observer could not read the stream's state; no owed message is judged this cycle"}, Code: "msg"},
	{Key: "role-reaper-failed", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"role claim reaper cycle failed"}, Code: "msg"},
	{Key: "interest-collection-refused", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"interest marker collection refused"}, Fields: []string{"reason"}, Code: "msg"},
	{Key: "kept-role-sweep-failed", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"listener kept role sweep could not read the stream's identity"}, Code: "msg"},
	{Key: "expiry-walk-stopped", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"expiry walk stopped early because a read or write it needs failed; each cycle goes on from the last message whose recipients are all recorded"}, Code: "msg"},
	{Key: "wake-retried", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"legion wake report not published; retrying until the bus takes it"}, Fields: []string{"dedupe_key", "kind"}, Code: "msg"},
	{Key: "wake-gave-up", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"legion wake report not published"}, Fields: []string{"kind", "attempts"}, Code: "msg"},
	{Key: "refused-publish-send", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"listener publish", "listener send"}, Where: map[string]string{"status": "503"}, Fields: []string{"outcome", "route"}, Code: "msg"},
	{Key: "role-send-failed", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"listener publish role send"}, Where: map[string]string{"delivery_status": "failed"}, Fields: []string{"attempts", "topic"}, Code: "msg"},
	{Key: "refused-registration", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"listener refused a registration whose principal it could not record first"}, Code: "msg"},
	{Key: "webhook-publish-failed", Phases: []string{recordedStop}, Source: "log", Prefix: "github publish failed:", Fields: []string{"event"}, Code: "const:github publish"},
	{Key: "stopped-itself", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"self-health disconnected failure threshold exceeded; terminating for restart", "received signal, shutting down", "envoy-listener shutdown complete"}, Fields: []string{"consecutive"}, Code: "msg"},
	{Key: "drain-failed", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"session consumer connection drain error", "role lane drain error", "nats drain error"}, Code: "msg"},
	{Key: "watchers-left", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"known session store watcher's consumer was left to the server: the connection was lost before its delete", "cistore watcher's consumer was left to the server: the connection was lost before its delete", "role claims watcher's consumer was left to the server: the connection was lost before its delete", "interest registry watcher's consumer was left to the server: the connection was lost before its delete", "session registry watcher's consumer was left to the server: the connection was lost before its delete"}, Fields: []string{"bucket"}, Code: "const: watcher's consumer was left to the server: the connection was lost before its delete"},
	{Key: "kept-answering-http", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"dispatch: request"}, Fields: []string{"status", "route", "caller"}, Code: "msg", AlsoBefore: "It logged {before} such lines from its start to T0, before NATS stopped."},
	{Key: "kept-scheduled-passes", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"dispatch duty: leased pass ran"}, Fields: []string{"lease"}, Code: "msg", AlsoBefore: "It logged {before} such lines from its start to T0, before NATS stopped."},
	{Key: "kept-checkpoint", Phases: []string{recordedStop}, Source: "log", Msgs: []string{"github_native_cost_receipt"}, Where: map[string]string{"kind": "checkpoint"}, Code: "msg", AlsoBefore: "It logged {before} such lines from its start to T0, before NATS stopped."},

	{Key: "health-503", Phases: []string{recordedStop}, Source: "driver", Program: "packages/envoy/cmd/listener", Probes: []string{"listener /healthz", "listener /readyz"}, Where: map[string]string{"kind": "health", "status": "503"}, Code: "answer:error",
		Name:  "answered health polls with HTTP 503",
		Words: "answered {count} poll{s} with HTTP 503 (from the test driver's poll records; polls: {tally:probe}; error in the answer: {tally:body.error|none}), {span}"},
	{Key: "health-200-nats-false", Phases: []string{recordedStop}, Source: "driver", Program: "packages/envoy/cmd/dispatch", Probes: []string{"dispatch /healthz"}, Where: map[string]string{"kind": "health", "status": "200", "body.nats": "false"}, Code: "answer:nats",
		Name:  "answered /healthz polls with HTTP 200 and nats false",
		Words: "answered {count} poll{s} of /healthz with HTTP 200 and nats false (from the test driver's poll records), {span}"},
	{Key: "ready-200", Phases: []string{recordedStop}, Source: "driver", Program: "packages/envoy/cmd/dispatch", Probes: []string{"dispatch /readyz"}, Where: map[string]string{"kind": "health", "status": "200", "body.ready": "true"}, Code: "answer:ready",
		Name:  "answered /readyz polls with HTTP 200 and ready true",
		Words: "answered {count} poll{s} of /readyz with HTTP 200 and ready true (from the test driver's poll records), {span}"},

	{Key: "reconnected", Phases: []string{recordedBack}, Source: "log", Msgs: []string{"NATS connection restored", "envoy nats reconnected"}, Fields: []string{"name:first"}, Code: "msg"},
	{Key: "rate-published", Phases: []string{recordedBack}, Source: "log", Msgs: []string{"github rate messages published: their reader reads them"}, Code: "msg"},
	{Key: "outbox-resumed", Phases: []string{recordedBack}, Source: "log", Msgs: []string{"dispatch outbox: took the publisher hold", "dispatch outbox: sent batch"}, Fields: []string{"sent", "first_id", "last_id"}, Code: "msg"},
	{Key: "ci-intake-bound", Phases: []string{recordedBack}, Source: "log", Msgs: []string{"dispatch ci intake: marked every issue with an open head after the bind"}, Fields: []string{"durable"}, Code: "const:: marked every issue with an open head after the bind"},
	{Key: "redelivery-sweep-ran", Phases: []string{recordedBack}, Source: "log", Msgs: []string{"webhook redelivery sweep"}, Fields: []string{"since", "deliveries", "redelivered"}, Code: "msg"},
	{Key: "durable-acks", Phases: []string{recordedBack}, Source: "log", Msgs: []string{"envoy.durable_ack"}, Fields: []string{"delivery_count", "outcome", "durable"}, Code: "msg"},
	{Key: "started-again", Phases: []string{recordedBack}, Source: "log", Msgs: []string{"envoy-listener ready (NATS connected)"}, Code: "msg"},
	{Key: "wake-published", Phases: []string{recordedBack}, Source: "log", Msgs: []string{"legion wake report published"}, Fields: []string{"attempts", "dedupe_key", "kind"}, Code: "msg"},
	{Key: "served-publish-send", Phases: []string{recordedBack}, Source: "log", Msgs: []string{"listener publish", "listener send"}, Where: map[string]string{"status": "200"}, Fields: []string{"outcome", "route"}, Code: "msg"},
	{Key: "registration-accepted", Phases: []string{recordedBack}, Source: "log", Msgs: []string{"listener registration accepted"}, Code: "msg"},
	{Key: "webhook-published", Phases: []string{recordedBack}, Source: "log", Msgs: []string{"github published"}, Fields: []string{"event"}, Code: "msg"},
	{Key: "health-back", Phases: []string{recordedBack}, Source: "driver", Program: "packages/envoy/cmd/listener", Probes: []string{"listener /healthz", "listener /readyz"}, Where: map[string]string{"kind": "health"}, Code: "answer:status",
		Name:  "answered health polls",
		Words: "answered {count} poll{s} with HTTP status {tally:status|no answer} (from the test driver's poll records; polls: {tally:probe}; status in the answer: {tally:body.status|none}), {span}"},
	{Key: "health-nats-true", Phases: []string{recordedBack}, Source: "driver", Program: "packages/envoy/cmd/dispatch", Probes: []string{"dispatch /healthz"}, Where: map[string]string{"kind": "health", "status": "200", "body.nats": "true"}, Code: "answer:nats",
		Name:  "answered /healthz polls with HTTP 200 and nats true",
		Words: "answered {count} poll{s} of /healthz with HTTP 200 and nats true (from the test driver's poll records), {span}"},
}

var recordedEndMsgs = []string{"legion daemon stopping", "dispatch: shutting down", "received signal, shutting down"}

type recordedGap struct {
	What     string
	Why      string
	Find     string
	File     string
	Msg      string
	Field    string
	Contains string
	Before   bool
}

var recordedGaps = []recordedGap{
	{What: "the session client (the pi-envoy plugin)", Find: "started", Contains: "session_client_cut.py",
		Why: "A Python stand-in (session_client_cut.py) took the session's place. No real session plugin ran, so what a session sees or does while NATS is stopped is not shown."},
	{What: "agents sending role and session messages", Find: "driver", Field: "what", Contains: "role",
		Why: "The test driver sent the messages agents send. How a real agent handles a refused send is not shown."},
	{What: "GitHub sending webhooks", Find: "driver", Field: "what", Contains: "webhook",
		Why: "The test driver signed and posted the webhooks. GitHub did not send them, so GitHub's own redelivery of the webhooks the listener could not publish is not shown."},
	{What: "a person using Dispatch", Find: "driver", Field: "what", Contains: "issue",
		Why: "The test driver posted the issue comments as a test user."},
	{What: "GitHub's API for Dispatch", Find: "started", Contains: "obs5-merge-gh.ts",
		Why: "A stand-in (obs5-merge-gh.ts) ran in place of GitHub's API. Dispatch's redelivery sweep after the stop listed 0 deliveries from it, so a redelivery of the webhooks that failed during the stop is not shown."},
	{What: "GitHub's API for the daemon", Find: "started", Contains: "gh_mitm.py",
		Why: "A stand-in (gh_mitm.py) ran in place of GitHub's API."},
	{What: "the secrets broker", Find: "started", Contains: "fake-broker.ts",
		Why: "The broker of Dispatch's end-to-end tests (packages/dispatch/e2e/fake-broker.ts) ran in place of a production secrets broker."},
	{What: "agents (Oh My Pi with the pi-legion and pi-envoy plugins)", Find: "log", File: "daemon.log", Msg: "legion daemon resolved OMP invocation for boot probes and panes", Field: "invocation", Contains: "omp-stub",
		Why: "The daemon's agent command was a stub (omp-stub), not Oh My Pi. No pane, worker shim or agent bridge ran, so nothing an agent does while NATS is stopped is shown."},
	{What: "the daemon's work on issues", Find: "log", File: "daemon.log", Msg: "workflow: no live record of the project names a repository, so the daemon serves no repository until an issue names one",
		Why: "No repository was named, so the daemon started no worker: its worker stream, launches and pods while NATS is stopped are not shown."},
	{What: "the Dispatch web page", Find: "file", File: "ws_live.jsonl",
		Why: "A stand-in client held Dispatch's live page socket; no browser ran the page, so what the page shows while NATS is stopped is not shown, and the socket is not drawn."},
	{What: "direct HTTP between the programs", Find: "log", File: "daemon.log", Msg: "legion daemon could not write to the agent registry; trying again", Field: "error", Contains: "127.0.0.1:47387",
		Why: "The daemon's requests to the listener went to port 47387, and the listener listened on port 47383 (its \"envoy-listener listening\" line): the harness's HTTP observer sat between them. What a direct connection gives the daemon after the listener stops is not shown."},
	{What: "a supervisor restarting a stopped program", Find: "restart", Contains: "packages/envoy/cmd/listener",
		Why: "Nothing in the run restarts a program: the listener stopped itself and the test harness started the next listener process. What Kubernetes or systemd would do after the listener stops itself is not shown."},
	{What: "a listener starting while NATS is stopped", Find: "record", Field: "g_listener_starts_while_nats_down",
		Why: "The run did not start a listener while NATS was stopped (its record lists this case as not run), so what a listener does when it starts without NATS is not shown."},
	{What: "more than one NATS server", Find: "log", File: "daemon.log", Msg: "NATS connection restored", Field: "server", Contains: "1 of 1",
		Why: "The run had one NATS server, so failover to another server is not shown."},
	{What: "Dispatch's task-progress reconciliation and backlink counts", Find: "log", File: "dispatch.log", Msg: "dispatch: a kept backlink count unit failed", Field: "error", Contains: "transaction_timeout", Before: true,
		Why: "They failed before, during and after the stop on a setting the test PostgreSQL lacks (transaction_timeout), so what NATS's stop does to them cannot be told apart."},
	{What: "NATS failing without a clean shutdown (a crash, a lost host, a network that drops packets)", Find: "nats", Contains: "Initiating Shutdown...",
		Why: "The NATS server was stopped cleanly: its log says it began shutting down. What the programs do when connections stay open until a ping fails is not shown."},
	{What: "NATS coming back without its stored messages", Find: "nats", Contains: "Restored ",
		Why: "The server came back with the same JetStream store: its log says it restored its streams. What the programs do when NATS comes back empty is not shown."},
}
