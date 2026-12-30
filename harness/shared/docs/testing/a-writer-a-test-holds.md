# A writer a test holds

A test that needs a live socket's writer held, so that frames queue behind it while the test sends the socket more frames, holds the writer itself:
it builds its rig on a `HeldWrites` listener (`packages/envoy/internal/dispatch/api/apitest/testserver/live_socket.go`), calls `Hold`, and waits with `WaitHeld` until a write waits at the gate.
Small TCP buffers and a page that reads nothing stall the writer only until the transport lets its write through, and the transport decides when that is.
Under gVisor, the runtime of Legion's worker pods, a write blocked for a third of a second completed the moment the page sent its next frame.
`TestARepeatedSubReplacesAnotherKind` then waited for a queued frame the writer had already written, and failed 8 of 300 runs.
Every slow-page row of the API's tests, the queue-overflow and slow-stream rows among them, holds the writer with `HeldWrites`.

A test that needs a close or a ping (gorilla/websocket's `WriteControl`) to wait for the connection's write lock holds the writer the same way, before the close or the ping comes.
gorilla holds that lock for each write to the connection, not for a whole message, so a writer that TCP backpressure stalls holds it only while the kernel blocks a write:
between two fragments of a frame it holds none, and a close that comes then takes the free lock and is written at once.
The relay socket rows of `packages/envoy/cmd/listener` build their rig with `withHeldWrites` (`relay_socket_fixture_test.go`), the same gate.
Use small TCP buffers and a client that reads nothing only to test the slow client itself, not to make `WriteControl` wait for a lock.
