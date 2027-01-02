package bus

import "github.com/nats-io/nats.go"

type SessionMessage struct {
	Subject   string
	Header    nats.Header
	StreamSeq uint64
}

const (
	pullStatusHeartbeat    = "100"
	pullStatusExpired      = "408"
	pullStatusNoResponders = "503"
)

func pullStatus(msg *nats.Msg) (status, description string) {
	if msg.Reply != "" {
		return "", ""
	}
	return msg.Header.Get("Status"), msg.Header.Get("Description")
}
