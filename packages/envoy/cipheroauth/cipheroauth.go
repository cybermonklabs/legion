package cipheroauth

import (
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oauthrefusal"
)

const LegionDaemonSessionPrefix = oauthwire.LegionDaemonSessionPrefix

func Refuses(status int) bool { return oauthrefusal.Refuses(status) }

func IsAccountSubject(subject string) bool { return oauthwire.AccountSubject.MatchString(subject) }
