package main

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/cmd/envoy-follow/follow"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
)

func byToken(natscred.TokenReader) login {
	return login{
		signIn: func(context.Context) (follow.SignedIn, error) {
			return follow.SignedIn{}, errors.New("Envoy has no sign-in for programs yet")
		},
		rights: func(string) native.TokenAnswer { return native.TokenAnswer{} },
	}
}
