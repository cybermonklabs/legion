package main

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	nats "github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var markProjectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

type suspendedRegistration struct {
	info  listenerwire.SessionInfo
	scope sessionScope
}

type sessionMarkReader func(context.Context, []string) ([]suspendedRegistration, error)

type sessionListingOptions struct {
	marks             sessionMarkReader
	dispatchPrincipal string
}

type sessionMarkStore struct {
	keys    func(context.Context, string, string) ([]string, error)
	request native.SessionMarkRequest
}

func (s sessionMarkStore) list(ctx context.Context, ids []string) ([]suspendedRegistration, error) {
	if ids == nil {
		keys, err := s.keys(ctx, native.SessionMarksBucket, native.SessionMarkKeyPrefix+">")
		if errors.Is(err, nats.ErrStreamNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		ids = make([]string, 0, len(keys))
		for _, key := range keys {
			if id, ok := strings.CutPrefix(key, native.SessionMarkKeyPrefix); ok {
				ids = append(ids, id)
			}
		}
	}
	group, readCtx := errgroup.WithContext(ctx)
	group.SetLimit(16)
	rows := make([]suspendedRegistration, len(ids))
	for i, id := range ids {
		if !native.ValidNativeSessionID(id) {
			continue
		}
		if readCtx.Err() != nil {
			break
		}
		group.Go(func() error {
			data, err := native.ReadSessionMark(readCtx, s.request, id)
			if err != nil {
				return err
			}
			if len(data) != 0 {
				rows[i] = decodeSuspendedRegistration(id, data)
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(rows, func(row suspendedRegistration) bool { return !row.scope.known }), nil
}

func decodeSuspendedRegistration(id string, data []byte) suspendedRegistration {
	var mark struct {
		native.SessionMarkState
		Title      string          `json:"title"`
		Host       string          `json:"host"`
		Visibility json.RawMessage `json:"visibility"`
	}
	if !utf8.Valid(data) || json.Unmarshal(data, &mark) != nil {
		return suspendedRegistration{}
	}
	if len(mark.Title) > 256 || len(mark.Host) > 64 {
		return suspendedRegistration{}
	}
	at := mark.StandingTime()
	if at == "" {
		return suspendedRegistration{}
	}
	var visibility struct {
		Projects []string        `json:"projects"`
		Unknown  json.RawMessage `json:"unknown"`
	}
	if json.Unmarshal(mark.Visibility, &visibility) != nil || visibility.Projects == nil ||
		visibility.Unknown != nil || len(visibility.Projects) > 64 {
		return suspendedRegistration{}
	}
	for i, key := range visibility.Projects {
		if !markProjectKey.MatchString(key) || (i != 0 && visibility.Projects[i-1] >= key) {
			return suspendedRegistration{}
		}
	}
	return suspendedRegistration{
		info: listenerwire.SessionInfo{
			SessionID: id, State: listenerwire.SessionSuspended, MarkedAt: at,
			Title: mark.Title, Host: mark.Host,
			Roles: []string{}, Topics: []string{}, Capabilities: []string{},
		},
		scope: sessionScope{projects: visibility.Projects, known: true},
	}
}
