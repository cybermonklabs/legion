package main

import (
	"context"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
)

const pollErrorsLogged = 3

type readErrors struct {
	name string
	lg   *log.Logger
	n    int
}

func (e *readErrors) add(err error) {
	if e.n++; e.n <= pollErrorsLogged {
		e.lg.Printf("%s: %v", e.name, err)
	}
}

func (e *readErrors) done() int {
	if e.n > pollErrorsLogged {
		e.lg.Printf("%s: %d reads failed in all", e.name, e.n)
	}
	return e.n
}

func pollPG(ctx context.Context, url string, from, to time.Time, every time.Duration, name string, lg *log.Logger, sample func(context.Context, *pgx.Conn) error) int {
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		lg.Printf("%s: %v", name, err)
		return 1
	}
	defer conn.Close(context.Background())
	return poll(ctx, from, to, every, name, lg, func(ctx context.Context) error { return sample(ctx, conn) })
}

func poll(ctx context.Context, from, to time.Time, every time.Duration, name string, lg *log.Logger, sample func(context.Context) error) int {
	errs := readErrors{name: name, lg: lg}
	for next := from; !next.After(to); {
		if !sleepUntil(ctx, next) {
			break
		}
		if err := sample(ctx); err != nil {
			if ctx.Err() != nil {
				break
			}
			errs.add(err)
		}
		next = next.Add(every)
		if behind := time.Since(next); behind > 0 {
			next = next.Add(behind.Truncate(every))
		}
	}
	return errs.done()
}
