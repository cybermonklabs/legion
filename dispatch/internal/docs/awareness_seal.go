package docs

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
)

// postgresAwareness is a body of the awareness relay as it goes through Postgres, where every login that
// can connect to the database can listen and send. It is sealed under the room bus's keys, for the
// channel in place of a subject, so only a process of this deployment reads it or can have made it.
//
// A notification is text of a limited length (roomSyncPayloadLimit), so the update is sealed as bytes,
// behind the JSON of the other members, and not as the base64 that the body holds.
func postgresAwareness(seal envoybus.RoomSeal, body string, now time.Time) (string, error) {
	var message awarenessMessage
	if err := json.Unmarshal([]byte(body), &message); err != nil {
		return "", fmt.Errorf("read an awareness body: %w", err)
	}
	update, err := base64.StdEncoding.DecodeString(message.Data)
	if err != nil {
		return "", fmt.Errorf("read the update of an awareness body: %w", err)
	}
	message.Data = ""
	plain, err := json.Marshal(message)
	if err != nil {
		return "", fmt.Errorf("encode an awareness body: %w", err)
	}
	return base64.RawStdEncoding.EncodeToString(seal.Seal(documentAwarenessChannel, append(plain, update...), now)), nil
}

func openPostgresAwareness(seal envoybus.RoomSeal, notification string, now time.Time) (body string, ok bool) {
	wire, err := base64.RawStdEncoding.DecodeString(notification)
	if err != nil {
		return "", false
	}
	plain, _, ok := seal.Open(documentAwarenessChannel, wire, now)
	if !ok {
		return "", false
	}
	var message awarenessMessage
	decoder := json.NewDecoder(bytes.NewReader(plain))
	if err := decoder.Decode(&message); err != nil {
		return "", false
	}
	message.Data = base64.StdEncoding.EncodeToString(plain[decoder.InputOffset():])
	opened, err := json.Marshal(message)
	return string(opened), err == nil
}

// postgresAwarenessBudget is how many bytes of an update fit in one notification beside the JSON of the
// other members.
func postgresAwarenessBudget(members int) int {
	return base64.RawStdEncoding.DecodedLen(roomSyncPayloadLimit) - envoybus.RoomSealOverhead - members
}
