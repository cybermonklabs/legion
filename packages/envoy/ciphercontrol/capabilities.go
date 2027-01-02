package ciphercontrol

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/cipheroauth"
)

const (
	metadataPath    = "/.well-known/oauth-authorization-server"
	deviceCodeGrant = "urn:ietf:params:oauth:grant-type:device_code"
	metadataTTL     = 5 * time.Second
)

// Capabilities is what the broker's own metadata says it serves.
type Capabilities struct {
	DeviceGrant    bool
	DispatchSignIn bool
}

// unread keeps a page that depends on the device grant, and offers no sign-in that the broker may
// refuse.
var unread = Capabilities{DeviceGrant: true}

type brokerMetadata struct {
	mu     sync.Mutex
	read   bool
	served Capabilities
	until  time.Time
	flight singleflight.Group
}

// Capabilities answers what the broker last said, read again after five seconds. A failed read
// answers the last good one; before there is one, it answers a default beside the read's error.
// An ended ctx counts as a failed read, and the read goes on for the next caller. A panic in the
// read is a failed read too, and it is logged, since a caller who gets the last good answer gets no error.
func (a *Approver) Capabilities(ctx context.Context) (Capabilities, error) {
	m := &a.metadata
	if served, fresh := m.fresh(); fresh {
		return served, nil
	}
	flight := m.flight.DoChan(metadataPath, func() (_ any, err error) {
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.Error("ciphercontrol: the read of the broker's metadata panicked", "panic", recovered, "stack", string(debug.Stack()))
				err = fmt.Errorf("read %s: the read panicked: %v", metadataPath, recovered)
			}
		}()
		if served, fresh := m.fresh(); fresh {
			return served, nil
		}
		// Every waiting caller shares this read, so one that goes away must not end it.
		served, err := a.readMetadata(context.WithoutCancel(ctx))
		if err != nil {
			return nil, err
		}
		m.keep(served)
		return served, nil
	})
	var err error
	select {
	case answer := <-flight:
		if answer.Err == nil {
			return answer.Val.(Capabilities), nil
		}
		err = answer.Err
	case <-ctx.Done():
		err = ctx.Err()
	}
	if served, read := m.last(); read {
		return served, nil
	}
	return unread, err
}

func (m *brokerMetadata) fresh() (Capabilities, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.served, m.read && time.Now().Before(m.until)
}

func (m *brokerMetadata) last() (Capabilities, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.served, m.read
}

func (m *brokerMetadata) keep(served Capabilities) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.read, m.served, m.until = true, served, time.Now().Add(metadataTTL)
}

// readMetadata sends no account token, since the page is public and can be read while the token
// cannot.
func (a *Approver) readMetadata(ctx context.Context) (Capabilities, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, a.url+metadataPath, nil)
	if err != nil {
		return Capabilities{}, err
	}
	_, body, err := answered(a.http, request)
	if err != nil {
		return Capabilities{}, err
	}
	var document struct {
		GrantTypesSupported []string `json:"grant_types_supported"`
		ScopesSupported     []string `json:"scopes_supported"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		return Capabilities{}, fmt.Errorf("read %s: %w", metadataPath, err)
	}
	return Capabilities{
		DeviceGrant:    slices.Contains(document.GrantTypesSupported, deviceCodeGrant),
		DispatchSignIn: slices.Contains(document.ScopesSupported, cipheroauth.ScopeDispatch),
	}, nil
}
