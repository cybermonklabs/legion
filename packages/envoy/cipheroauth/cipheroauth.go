package cipheroauth

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oauthrefusal"
)

const LegionDaemonSessionPrefix = oauthwire.LegionDaemonSessionPrefix

func Refuses(status int) bool { return oauthrefusal.Refuses(status) }
