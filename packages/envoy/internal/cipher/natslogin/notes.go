package natslogin

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ends"
)

// NoteEvery is how often a program says anew what holds of it.
const NoteEvery = 5 * time.Second

// Notes are where the programs that decide the hub's sign-ins tell each other what holds of them.
func (l *Login) Notes() ends.Store {
	return ends.Store{Pool: l.Database.Pool, Schema: l.Database.Schema}
}

// KeepNotes stores every NoteEvery until ctx ends, once the database can be read, each note that holding then answers.
func (l *Login) KeepNotes(ctx context.Context, holding func() []string) {
	select {
	case <-l.Database.Ready():
	case <-ctx.Done():
		return
	}
	ticker := time.NewTicker(NoteEvery)
	defer ticker.Stop()
	for failing := false; ; {
		writing, cancel := context.WithTimeout(ctx, NoteEvery)
		var err error
		for _, note := range holding() {
			err = errors.Join(err, l.Notes().Looked(writing, note))
		}
		cancel()
		switch {
		case ctx.Err() != nil:
			return
		case err != nil && !failing:
			l.options.Log.Warn("the login cannot tell the other copies what holds of it until the database takes it", "error", err)
		case err == nil && failing:
			l.options.Log.Info("the login tells the other copies again what holds of it")
		}
		failing = err != nil
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
