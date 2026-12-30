// Package unbuilt is a package of the module that no program builds: its site prints nothing.
package unbuilt

import "github.com/nats-io/nats.go"

func streamInfo(js nats.JetStreamContext) error {
	_, err := js.StreamInfo("STREAM")
	return err
}
