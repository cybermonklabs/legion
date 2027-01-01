package core

import (
	"context"

	"fmt"

	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func ActorPerson(actor model.Actor) (string, bool) {
	if actor.Kind == "user" {
		return model.CanonicalLogin(actor.ID), true
	}
	if actor.Owner != nil {
		return model.CanonicalLogin(*actor.Owner), true
	}
	return "", false
}

func AllowedLogin(ctx context.Context, q Queryer, login string) (string, error) {
	canonical := model.CanonicalLogin(login)
	known, err := signedIn(ctx, q, canonical)
	if err != nil {
		return "", err
	}
	if !known {
		return "", Errorf(apicode.AssigneeNotAllowed, "%q has not signed in to Dispatch", strings.TrimSpace(login))
	}
	return canonical, nil
}

func signedIn(ctx context.Context, q Queryer, canonical string) (bool, error) {
	if canonical == "" {
		return false, nil
	}
	var known bool
	if err := q.QueryRow(ctx, `select exists(select 1 from people where email = $1)`, canonical).Scan(&known); err != nil {
		return false, fmt.Errorf("read whether a person has signed in: %w", err)
	}
	return known, nil
}

type DirectoryPerson struct {
	Name  *string `json:"name"`
	Email string  `json:"email"`
}
