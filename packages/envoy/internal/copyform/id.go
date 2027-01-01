package copyform

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const messageIDTag = "envoy-message-id-v1"

func messageID(message Message, eventID string) (string, native.PublicationDigest, error) {
	var msgID string
	if ids := message.Header[native.HeaderNatsMsgID]; len(ids) > 0 {
		msgID = ids[0]
	}
	sender := native.StatedSender(message.Frame.Data())
	publication, _ := native.SourcePublicationID(msgID, message.LogID, message.Seq)
	digest, err := native.ComputePublicationDigest(sender, publication, message.Frame.Subject())
	if err != nil {
		return "", digest, err
	}
	if sender != "" && publication.Kind == native.PublicationIDKindMsgID {
		return digest.String(), digest, nil
	}
	w := NewIDWriter(messageIDTag)
	w.Text(message.Frame.Subject())
	w.Text(eventID)
	return w.Sum(), digest, nil
}

// IDWriter hashes the fields of an id behind its tag. Each text goes in behind its length in eight
// big-endian bytes, and a number as eight big-endian bytes, so no two lists of fields give one id.
// Whoever makes an id for something that is no message takes a tag of its own.
type IDWriter struct{ hash hash.Hash }

// NewIDWriter begins an id with tag.
func NewIDWriter(tag string) IDWriter {
	w := IDWriter{hash: sha256.New()}
	w.Text(tag)
	return w
}

// Text adds a text.
func (w IDWriter) Text(s string) {
	w.Number(uint64(len(s)))
	w.hash.Write([]byte(s))
}

// Number adds a number.
func (w IDWriter) Number(n uint64) {
	var encoded [8]byte
	binary.BigEndian.PutUint64(encoded[:], n)
	w.hash.Write(encoded[:])
}

// Sum is the id of the fields so far.
func (w IDWriter) Sum() string {
	var out [sha256.Size]byte
	return hex.EncodeToString(w.hash.Sum(out[:0]))
}
