package rawapi

import "github.com/nats-io/nats.go"

type privateConnection = nats.Conn
type privateCallback func(*privateConnection)

func LocalAliasLeak() *privateConnection { return nil }
func LocalCallbackLeak(privateCallback)  {}
