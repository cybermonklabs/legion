package sessionlist

import (
	"context"
	"errors"
	"time"
)

type Look struct {
	Generation    string
	Session       string
	Age           time.Duration
	First, Second []string
}

type Question int

const (
	First Question = iota + 1
	Second
)

func (l Look) Owed(servers []string) (first, second []string) { return nil, nil }

func (s Store) OpenLooks(ctx context.Context) ([]Look, error) { return nil, errors.New("not built") }

func (s Store) Absent(ctx context.Context, generation string, asked Question, servers []string) error {
	return errors.New("not built")
}

func (s Store) EndLook(ctx context.Context, generation string) error { return errors.New("not built") }

func (s Store) FinishLooks(ctx context.Context, servers []string) error {
	return errors.New("not built")
}
