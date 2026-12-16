// Package bussig signs and verifies the messages of the bus lanes one producer alone writes, so a
// reader acts on a lane message only when that producer's key signed it. A NATS user's grants
// do not prove who stored a message: any client of the hub's account can have the server store
// bytes on a lane through a reply subject or a JetStream answer. A forged message can still be
// stored, but no reader acts on it.
//
// # The signature
//
// The producer signs with Ed25519 and adds four headers: Legion-Signature, Legion-Key-Id (its
// public key), Legion-Signed-At (Unix milliseconds) and, when it signs any field headers,
// Legion-Signed-Fields (their names, comma-separated, in signed order). Keys, key ids and
// signatures are base64url with no padding, read strictly. The signed text is one line per item,
// each ending "\n", in this order:
//
//	<purpose>
//	key-id <key id>
//	subject <subject>
//	msg-id <Nats-Msg-Id, or nothing>
//	<field header, as spelled> <its value>     one line per signed field
//	signed-at <Unix milliseconds>
//	body-sha256 <hex SHA-256 of the payload>
//
// No item holds a control character, so no two messages share a text, and none begins or ends
// with white space (Unicode White_Space or U+FEFF), which nats.go trims from a header value as it
// sends it and nats.js as it reads it. Each signed field must be present, empty or not, so an
// absent field and an empty one differ. The purpose opens the text,
// so a signature made for one lane is no signature on another. The TypeScript twin in
// packages/envoy-client verifies the same text, and both run the vectors in
// packages/contracts/fixtures/bus-signatures.
//
// # Lanes, trust and the cutover
//
// A lane is a subject prefix with its purpose and the names of its trust files. A message on an
// agent subject whose envelope names a lane's source (github or dispatch) in any of its source
// members is judged on that lane, and on both when it names both: a session shows such a message
// as that producer's word.
//
// A reader holds its trust in a directory, a mounted ConfigMap in the cluster: per lane, a file of
// key ids (two during a rotation) and a file holding the lane's cutover instant. WatchTrust reloads
// the directory when the kubelet swaps it, so a rotation or a cutover is one ConfigMap change and
// no restart, and a reload it cannot read keeps the last good trust. A session's plugin takes the
// same trust from its listener's registration answer (listenerwire.BusTrust).
//
// Readers count before they refuse. Until a lane's cutover is in force for a message, a message
// with no signature, a bad one or a replay passes and is counted, so the operator chooses the
// cutover once the producer signs everything; from then on the Gate refuses it. A message stored
// before the cutover still passes, until the stream can no longer hold one (StoreRetention after
// the cutover). A message with no store time is judged as stored at the reader's clock. A signed
// message is a replay when it was stored more than MaxStoreLag from its signing, or signed longer
// ago than the stream holds a message, which bounds a replay whose store time a forger wrote.
// Times are compared to the millisecond.
package bussig
