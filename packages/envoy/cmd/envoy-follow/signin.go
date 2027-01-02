package main

import (
	"cmp"
	"context"
	"errors"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cmd/envoy-follow/follow"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/program"
)

func byToken(tokens natscred.TokenReader) func(context.Context) (follow.SignedIn, error) {
	return func(context.Context) (follow.SignedIn, error) {
		token, err := tokens.Read()
		if err != nil {
			return follow.SignedIn{}, err
		}
		issuer, account, err := natscred.IssuerAndAccount(token)
		if err != nil {
			return follow.SignedIn{}, err
		}
		name, err := program.Name(issuer, account)
		if err != nil {
			return follow.SignedIn{}, &follow.AccountError{Account: account, Fault: cmp.Or(errors.Unwrap(err), err).Error()}
		}
		return follow.SignedIn{Program: name, Account: account, Options: []nats.Option{nats.UserInfo(natscred.ProgramUser, token)}}, nil
	}
}
