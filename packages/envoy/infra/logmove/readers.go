package logmove

import (
	"context"
	"fmt"
)

// placeable says whether nats-server sets the reader to a number that it is given. It does not for one that
// started at the newest message: that one stands right when it is made once the old one has read everything.
func (r *reader) placeable() bool {
	switch r.Config.text("deliver_policy") {
	case "all", "by_start_sequence", "by_start_time":
		return true
	}
	return false
}

func (r *reader) done() bool { return r.Pending == 0 && r.AckPending == 0 }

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

// placeReaders sets each reader to the message after its last one that is acknowledged without a gap. What it
// acknowledged past that comes to it again.
func (m *Move) placeReaders(ctx context.Context, p *pair) error {
	var stand []reader
	for ; ; _ = pause(ctx, readPause) {
		var err error
		if stand, err = readers(ctx, m.Old, p.Stream); err != nil {
			return err
		}
		var reading *reader
		for i := range stand {
			if !stand[i].placeable() && !stand[i].done() {
				reading = &stand[i]
			}
		}
		if reading == nil {
			break
		}
		if ctx.Err() != nil {
			return fmt.Errorf("the reader %s starts at the newest message and has %d messages to read and %d to acknowledge", reading.Name, reading.Pending, reading.AckPending)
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
		if err := call(ctx, p.To, "CONSUMER.RESET."+p.Stream+"."+r.Name, settings{"seq": next}, nil); err != nil {
			return fmt.Errorf("the reader %s: %w", r.Name, err)
		}
	}
	return nil
}

func purge(ctx context.Context, at Asker, stream string, what settings) error {
	return call(ctx, at, "STREAM.PURGE."+stream, what, nil)
}

// subjects are the subjects of the store's messages, each with how many it has.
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
