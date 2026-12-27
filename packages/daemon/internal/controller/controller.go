package controller

import (
	"crypto/rand"
	"crypto/sha256"
	"time"
)

type Record struct {
	Generation     uint64
	CapabilityHash []byte
	Session        string
	SecretHash     []byte
	RegisteredAt   time.Time
	PluginContract int
}

func (r Record) Registered() bool { return r.Session != "" }

func UnheldCapability() []byte {
	sum := sha256.Sum256([]byte(rand.Text()))
	return sum[:]
}
