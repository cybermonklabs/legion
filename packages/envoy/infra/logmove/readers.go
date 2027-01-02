package logmove

import (
	"cmp"
	"context"
	"errors"
	"fmt"
)

func (r *reader) placeable() bool {
	switch r.Config.text("deliver_policy") {
	case "all", "by_start_sequence", "by_start_time":
		return true
	}
	return false
}

func (r *reader) subjects() []string {
	if many, ok := r.Config["filter_subjects"].([]any); ok && len(many) > 0 {
		subjects := make([]string, len(many))
		for i, subject := range many {
			subjects[i] = fmt.Sprint(subject)
		}
		return subjects
	}
	return []string{cmp.Or(r.Config.text("filter_subject"), ">")}
}

func (r *reader) done(ctx context.Context, at Asker, stream string) (bool, error) {
	if r.Pending > 0 || r.AckPending > 0 {
		return false, nil
	}
	for _, subject := range r.subjects() {
		last, err := readMessage(ctx, at, stream, settings{"last_by_subj": subject})
		if err != nil {
			return false, err
		}
		if last != nil && last.Seq > r.Delivered.Stream {
			return false, nil
		}
	}
	return true, nil
}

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

func makeReader(ctx context.Context, p *pair, r *reader) error {
	config := r.Config.withMetadata(func(map[string]any) {})
	if len(config.metadata()) == 0 {
		delete(config, "metadata")
	}
	return call(ctx, p.To, "CONSUMER.CREATE."+p.Stream+"."+r.Name, settings{"stream_name": p.Stream, "config": config}, nil)
}

func (m *Move) makeReaders(ctx context.Context, p *pair) error {
	stand, err := readers(ctx, m.Old, p.Stream)
	if err != nil {
		return err
	}
	for _, r := range stand {
		if !r.placeable() {
			continue
		}
		if err := makeReader(ctx, p, &r); err != nil {
			return fmt.Errorf("the reader %s: %w", r.Name, err)
		}
	}
	return nil
}

func (m *Move) placeReaders(ctx context.Context, p *pair) error {
	var stand []reader
	for ; ; _ = pause(ctx, readPause) {
		var err error
		if stand, err = readers(ctx, m.Old, p.Stream); err != nil {
			return err
		}
		var reading *reader
		for i := range stand {
			if stand[i].placeable() {
				continue
			}
			done, err := stand[i].done(ctx, m.Old, p.Stream)
			if err != nil {
				return fmt.Errorf("the reader %s: %w", stand[i].Name, err)
			}
			if !done {
				reading = &stand[i]
			}
		}
		if reading == nil {
			break
		}
		if ctx.Err() != nil {
			return fmt.Errorf("the reader %s starts at the newest message and has not read everything: it stands at number %d, with %d messages to read and %d to acknowledge", reading.Name, reading.Delivered.Stream, reading.Pending, reading.AckPending)
		}
	}
	for _, r := range stand {
		if err := makeReader(ctx, p, &r); err != nil {
			return fmt.Errorf("the reader %s: %w", r.Name, err)
		}
		if !r.placeable() {
			continue
		}
		next := min(r.AckFloor.Stream, p.new.State.LastSeq) + 1
		if r.Config.text("deliver_policy") == "by_start_sequence" {
			next = max(next, uint64(r.Config.number("opt_start_seq")))
		}
		place := func(seq uint64) error {
			return call(ctx, p.To, "CONSUMER.RESET."+p.Stream+"."+r.Name, settings{"seq": seq}, nil)
		}
		err := place(next)
		if r.Config.text("deliver_policy") == "by_start_time" && refusedWith(err, codeInvalidReset) {
			first, failed := readMessage(ctx, p.To, p.Stream, settings{"seq": next, "next_by_subj": ">"})
			if failed != nil {
				return fmt.Errorf("the reader %s: %w", r.Name, failed)
			}
			next = p.new.State.LastSeq + 1
			if first != nil {
				next = first.Seq
			}
			err = place(next)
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
