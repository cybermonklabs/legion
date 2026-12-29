package onepassword

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/shellword"
)

const tokenVariable = "OP_SERVICE_ACCOUNT_TOKEN"

const accountVariable = "OP_ACCOUNT"

type OpAccount struct {
	Email          string
	ServiceAccount bool
}

func opWhoami(ctx context.Context, run secretstore.RunChild, deadline secretstore.CallDeadline) (OpAccount, error) {
	ctx, cancel := deadline.Bound(ctx)
	defer cancel()
	out, err := runOp(ctx, run, nil, "whoami", "--format", "json")
	if err != nil {
		return OpAccount{}, fmt.Errorf("op is signed in to no account it can use: sign in with `op signin`, or set %s: %w", tokenVariable, failure("op whoami", err))
	}
	var who struct {
		Email    string `json:"email"`
		UserType string `json:"user_type"`
	}
	if err := json.Unmarshal(out, &who); err != nil {
		return OpAccount{}, fmt.Errorf("op whoami printed output this build cannot read: %w", err)
	}
	return OpAccount{Email: who.Email, ServiceAccount: who.UserType == "SERVICE_ACCOUNT" || who.Email == ""}, nil
}

type sdkSignIn struct{}

func (sdkSignIn) Identity() string { return tokenVariable + ": a 1Password service account" }

func (sdkSignIn) ChooseAnother() string {
	return "choose another by setting " + tokenVariable + " to another service account's token, or unset it to sign in as op does"
}

func (sdkSignIn) RerunPrefix() string { return "" }

func (sdkSignIn) PersonEmail(context.Context) (string, error) {
	return "", errors.New("a service account names no person")
}

type opSignIn struct {
	account   OpAccount
	opAccount string
}

func (s opSignIn) Identity() string {
	if s.account.ServiceAccount {
		return "op: a service account"
	}
	return "op: " + s.account.Email
}

func (opSignIn) ChooseAnother() string {
	return "choose another with " + accountVariable + " (one of op's accounts) or " + tokenVariable + " (a service account's token)"
}

func (s opSignIn) RerunPrefix() string {
	if s.opAccount == "" {
		return ""
	}
	return accountVariable + "=" + shellword.Word(s.opAccount) + " "
}

func (s opSignIn) PersonEmail(context.Context) (string, error) {
	if s.account.ServiceAccount {
		return "", errors.New("op is signed in as a service account, which names no person")
	}
	return strings.ToLower(s.account.Email), nil
}
