package main

import (
	"cmp"
	"context"
	"net/url"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/backends"
)

var sourceSettingsTimeout = 5 * time.Second

type source struct {
	host  string
	store string
	kind  string
}

func brokerSource(base cipheraddr.Address) source {
	return source{host: brokerHost(base)}
}

func brokerHost(base cipheraddr.Address) string {
	shown := base.String()
	parsed, err := url.Parse(shown)
	if err != nil || parsed.Host == "" {
		return shown
	}
	return parsed.Host
}

func (s source) describe(ctx context.Context, c *client) source {
	ctx, cancel := context.WithTimeout(ctx, sourceSettingsTimeout)
	defer cancel()
	settings, err := c.Settings(ctx)
	if err != nil {
		return s
	}
	return s.withSettings(settings)
}

func (c *client) source(ctx context.Context) source {
	return brokerSource(c.baseURL).describe(ctx, c)
}

func (s source) withSettings(settings Settings) source {
	b, err := backends.Lookup(cmp.Or(settings.Store, secretstore.DefaultName))
	if err != nil {
		s.kind = settings.words(settings.Store)
		s.store = s.kind
		return s
	}
	s.kind = b.Kind()
	s.store = s.kind
	if place := b.Place(settings.store()); place != "" {
		s.store += " " + place
	}
	return s
}

func (s source) String() string {
	if s.kind == "" {
		return "the broker " + brokerURLVar + " names"
	}
	return "the broker " + brokerURLVar + " names (" + s.kind + ")"
}

func (s source) brokerAt() string {
	if s.host == "" {
		return "the broker"
	}
	return "the broker at " + s.host
}

func (s source) asked() string {
	return "; asked " + s.String()
}

func (s source) storeName() string {
	if s.store == "" {
		return "the secret store " + s.brokerAt() + " names"
	}
	return s.store
}
