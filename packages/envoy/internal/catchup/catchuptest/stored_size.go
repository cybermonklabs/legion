//go:build unix

package catchuptest

// StoredSize is the bytes a stream takes for a message of subject, header and data. nats-server's
// file store keeps each message as one record: its length, sequence, time and subject length, the
// subject, the header's length where it has a header, the header, the data and a hash, 30 bytes
// beside subject and data, 34 with a header (fileStoreMsgSize, nats-server v2.15.1), and a stream's
// stored bytes are the sum of its records. header is each of the message's header keys with its
// values; a nats.Header is that map, so its caller passes one as it is. The header counts as
// nats.go sends it: NATS/1.0 and CRLF, a line "<key>: <value>" and CRLF for each value, and a CRLF;
// nats.go trims each value's surrounding space, so the size never counts fewer bytes than are sent.
// A memory store takes fewer bytes for the same message, so the size bounds both.
func StoredSize(subject string, header map[string][]string, data []byte) uint64 {
	size := uint64(30 + len(subject) + len(data))
	if len(header) == 0 {
		return size
	}
	size += 4 + uint64(len("NATS/1.0\r\n")+len("\r\n"))
	for key, values := range header {
		for _, value := range values {
			size += uint64(len(key) + len(": ") + len(value) + len("\r\n"))
		}
	}
	return size
}
