package signinlist

import (
	"context"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/signinends"
)

// Settings are what the list needs of the program that signs people in by it.
type Settings struct {
	Client   signinends.Client
	Source   string
	Database *logindb.Database
	Registry *metrics.Registry
}

// List is the sign-in service's list of ends as one program reads and applies it.
type List struct {
	// Standing answers what the list says of a sign-in, as Store.StandingTogether does.
	Standing func(context.Context, []Record) (Standing, error)
}

// Open opens nothing yet.
func Open(Settings) (*List, error) { return nil, nil }

// Close closes nothing yet.
func (l *List) Close() {}

// Run reads nothing yet.
func (l *List) Run(context.Context, func(context.Context) error) {}
