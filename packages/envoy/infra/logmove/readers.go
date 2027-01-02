package logmove

import (
	"context"
	"errors"
	"fmt"
)

func (m *Move) unread(ctx context.Context) (messages uint64, where string, err error) {
	if m.ReadOut.Stream == "" {
		return 0, "", nil
	}
	store, err := readStream(ctx, m.Old, m.ReadOut.Stream)
	if store == nil || err != nil {
		return 0, "", err
	}
	var r reader
	if err := call(ctx, m.Old, "CONSUMER.INFO."+m.ReadOut.Stream+"."+m.ReadOut.Reader, settings{}, &r); err != nil {
		return 0, "", err
	}
	if r.Pending == 0 && r.AckPending == 0 && (r.Delivered.Stream >= store.State.LastSeq || store.State.Messages == 0) {
		return 0, "", nil
	}
	return max(r.Pending, 1), fmt.Sprintf("the reader %s of %s stands at number %d of %d, with %d messages to read and %d to acknowledge",
		m.ReadOut.Reader, m.ReadOut.Stream, r.Delivered.Stream, store.State.LastSeq, r.Pending, r.AckPending), nil
}

func (m *Move) readOut(ctx context.Context) error {
	stood := ""
	for {
		unread, where, err := m.unread(ctx)
		if err != nil && stood != "" && ctx.Err() != nil {
			return errors.New(stood)
		}
		if unread == 0 || err != nil {
			return err
		}
		if stood = where; pause(ctx, readPause) != nil {
			return errors.New(stood)
		}
	}
}

func (r *reader) moved() settings {
	config := r.Config.withMetadata(func(map[string]any) {})
	if len(config.metadata()) == 0 {
		delete(config, "metadata")
	}
	switch config.text("deliver_policy") {
	case "all", "by_start_sequence", "by_start_time":
	default:
		config["deliver_policy"], config["opt_start_seq"] = "by_start_sequence", 1
	}
	return config
}

func (r *reader) next(store settings) uint64 {
	if r.Config.text("ack_policy") == "none" && store.number("max_msgs_per_subject") == 1 {
		return 1
	}
	return r.AckFloor.Stream + 1
}

func (m *Move) makeReaders(ctx context.Context, p *pair) ([]reader, error) {
	stand, err := readers(ctx, m.Old, p.Stream)
	if err != nil {
		return nil, err
	}
	for _, r := range stand {
		made := func() error {
			return call(ctx, p.To, "CONSUMER.CREATE."+p.Stream+"."+r.Name, settings{"stream_name": p.Stream, "config": r.moved()}, nil)
		}
		err := made()
		if refusedWith(err, codeConsumerRefused) {
			if err = deleteReader(ctx, p.To, p.Stream, r.Name); err == nil {
				err = made()
			}
		}
		if err != nil {
			return nil, fmt.Errorf("the reader %s: %w", r.Name, err)
		}
	}
	return stand, nil
}

func deleteReader(ctx context.Context, at Asker, stream, name string) error {
	err := call(ctx, at, "CONSUMER.DELETE."+stream+"."+name, settings{}, nil)
	if refusedWith(err, codeConsumerNotFound) {
		return nil
	}
	return err
}

func (m *Move) placeReaders(ctx context.Context, p *pair) error {
	stand, err := m.makeReaders(ctx, p)
	if err != nil {
		return err
	}
	for _, r := range stand {
		next := min(r.next(p.old.Config), p.new.State.LastSeq+1)
		if r.Config.text("deliver_policy") == "by_start_sequence" {
			next = max(next, uint64(r.Config.number("opt_start_seq")))
		}
		err := call(ctx, p.To, "CONSUMER.RESET."+p.Stream+"."+r.Name, settings{"seq": next}, nil)
		if r.Config.text("deliver_policy") == "by_start_time" && refusedWith(err, codeInvalidReset) {
			continue
		}
		if err != nil {
			return fmt.Errorf("the reader %s: %w", r.Name, err)
		}
	}
	return nil
}

func purge(ctx context.Context, at Asker, stream string, what settings) error {
	return call(ctx, at, "STREAM.PURGE."+stream, what, nil)
}

func subjects(ctx context.Context, at Asker, stream string) (map[string]uint64, error) {
	found := map[string]uint64{}
	for offset := 0; ; {
		var page struct {
			Total int `json:"total"`
			State struct {
				Subjects map[string]uint64 `json:"subjects"`
			} `json:"state"`
		}
		if err := call(ctx, at, "STREAM.INFO."+stream, settings{"subjects_filter": ">", "offset": offset}, &page); err != nil {
			return nil, err
		}
		for subject, n := range page.State.Subjects {
			found[subject] = n
		}
		if offset += len(page.State.Subjects); offset >= page.Total || len(page.State.Subjects) == 0 {
			return found, nil
		}
	}
}
