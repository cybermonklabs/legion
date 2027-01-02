# A test that counts the refusals in a NATS server's log

nats-server sends a client the refusal of a publish before it writes the line of that refusal to its log.
So a test that counts these lines as soon as its client has the refusal can miss the last one.

The server handles the operations of one connection in order, so its answer to a later round trip on the refused connection comes after the line of each earlier refusal.
A test that says how many refusals the server logged makes that round trip first, and its count then holds a refusal that nobody expected too.
`awaitRefusalsLogged` (`packages/envoy/cmd/listener/role_takeover_grant_test.go`) makes it with `bus.SessionConsumers.ReadDelivered`.
`ReadDelivered` makes no round trip on a connection that is down at that moment, so the count is exact only while the connection stays up.
