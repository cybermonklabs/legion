//go:build natslive

package logmove

import (
	"context"
)

func createStream(ctx context.Context, at Asker, config settings) error {
	return call(ctx, at, "STREAM.CREATE."+config.text("name"), config, nil)
}

func updateStream(ctx context.Context, at Asker, config settings) error {
	return call(ctx, at, "STREAM.UPDATE."+config.text("name"), config, nil)
}

func deleteStream(ctx context.Context, at Asker, stream string) error {
	err := call(ctx, at, "STREAM.DELETE."+stream, settings{}, nil)
	if refusedWith(err, codeStreamNotFound) {
		return nil
	}
	return err
}

func purge(ctx context.Context, at Asker, stream string, what settings) error {
	return call(ctx, at, "STREAM.PURGE."+stream, what, nil)
}

func hold(ctx context.Context, at Asker, store *streamInfo, tookOver *uint64) error {
	next, err := store.Config.held()
	if err == nil && tookOver != nil {
		next, err = next.noted(*tookOver)
	}
	if err != nil {
		return err
	}
	return updateStream(ctx, at, next)
}

func unhold(ctx context.Context, at Asker, store *streamInfo) error {
	next, err := store.Config.opened()
	if err != nil {
		return err
	}
	return updateStream(ctx, at, next)
}

func makeCursor(ctx context.Context, at Asker, stream, name string) (server string, err error) {
	k := (&Service{Old: at, Say: func(string, ...any) {}}).keeper(Store{Stream: stream, To: at})
	return k.compare(ctx, at, name[len(compareReader):])
}
