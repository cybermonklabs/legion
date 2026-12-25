# Row 126's start-guard control (INFRA-8446; INFRA-7852 2aab360c, INFRA-8086 8d8d7a1d)

- forcing.patch, sha256 84e4e9d0bfae1befe50b24bc24344a6a13b87c44ae1c16dc2f941109a09c4d41: adds internal/testnats/hooks_stream_requests.go (HoldStreamRequests) and edits stream_replicas_test.go:54 and :59 in place.
  After the test's own create and settle, 200 holds at client.publish catch each JetStream API request about ENVOY_NOTIFICATIONS
  from a client connection, one hold per send the server reads; all are released 45 s after the first is reached, on the helper's own timer.
  A resend on a connection whose server read loop is parked stays unread behind that hold.
- Applies unchanged at the base 00940de753ea and at the head e812cf1362c8 (git apply, no fuzz).
- Run: CGO_ENABLED=1 GOGC=20 GOMAXPROCS=2 GOFLAGS=-p=1 bash scripts/forced-order.sh -tests TestAListenerStartKeepsAThreeCopyStreamsCopiesByteLimitAndIDAsItCorrectsTheStream/no_duplicate_window ./cmd/listener
- base-00940de753ea.txt: one unrecorded base run, 2026-12-25T11:54:57Z, failed at stream_replicas_test.go:56 (startListenerStream's t.Fatalf at :37, reported at the
  caller's line because of t.Helper()): "start the listener's stream with 3 replicas and byte limit 8388608: ENVOY_NOTIFICATIONS STREAM.INFO: 7 sends drew no answer
  when the wait ended: ... the start's hang guard passed after 36s". Sends 1, 4, 5, 6 and 7 are held on their own holds (n1, n2, n3, n1, n2); sends 2 and 3
  (the client's sent=1 and sent=2 lines) went out on n1 behind send 1 before n1 went stale.
- The head arm runs at the round's pushed head.
- Reader: Start126v2Reader (fresh-reader, ran nothing), in reader-report.md.
