package consumernames

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go/jetstream"
)

func (n *Names) fixed(logical string) string {
	return n.cfg.Fixed(logical)
}

func (n *Names) freshOf(logical, name string) bool {
	suffix, ok := strings.CutPrefix(name, n.cfg.Prefix(logical)+"~")
	return ok && suffix != "" && !strings.ContainsFunc(suffix, func(r rune) bool {
		return (r < '0' || '9' < r) && (r < 'a' || 'z' < r) && (r < 'A' || 'Z' < r)
	})
}

func (n *Names) check(logical string, record Record) error {
	refuse := func(field, name string) error {
		return fmt.Errorf("%w: the key %s's %s %q is no %s~<random> name", ErrMalformedRecord, logical, field, name, n.cfg.Prefix(logical))
	}
	if record.Current != "" && !n.freshOf(logical, record.Current) {
		return refuse("current", record.Current)
	}
	for _, name := range record.Retired {
		if !n.freshOf(logical, name) {
			return refuse("retired name", name)
		}
	}
	if op := record.Op; op != nil {
		if op.Candidate != "" && !n.freshOf(logical, op.Candidate) {
			return refuse("candidate", op.Candidate)
		}
		if op.Old != "" && op.Old != n.fixed(logical) && !n.freshOf(logical, op.Old) {
			return fmt.Errorf("%w: the key %s's old name %q is neither a %s~<random> name nor its fixed name %s", ErrMalformedRecord, logical, op.Old, n.cfg.Prefix(logical), n.fixed(logical))
		}
	}
	return nil
}

func (n *Names) metadata(logical string) map[string]string {
	if n.cfg.Metadata != nil {
		return n.cfg.Metadata(logical)
	}
	return map[string]string{LogicalMetadataKey: logical}
}

func (n *Names) Owns(logical string, info *jetstream.ConsumerInfo) error {
	return owns(logical, n.fixed(logical), n.metadata(logical), info)
}

// Owns says why info is no consumer of the key logical: ErrMalformedRecord where its metadata does not name
// the key. A consumer of the key's fixed name is always its own.
func (n Naming) Owns(logical string, info *jetstream.ConsumerInfo) error {
	return owns(logical, n.Fixed(logical), n.Metadata(logical), info)
}

func owns(logical, fixed string, metadata map[string]string, info *jetstream.ConsumerInfo) error {
	if info.Name == fixed {
		return nil
	}
	for key, want := range metadata {
		if got, ok := info.Config.Metadata[key]; !ok || got != want {
			return fmt.Errorf("%w: the consumer %s that the key %s's record names carries %s=%q, not %q", ErrMalformedRecord, info.Name, logical, key, got, want)
		}
	}
	return nil
}

func (n *Names) info(ctx context.Context, logical, name string) (*jetstream.ConsumerInfo, error) {
	info, err := n.cfg.Server.Info(ctx, name)
	if err != nil {
		return nil, err
	}
	if err := n.Owns(logical, info); err != nil {
		return nil, err
	}
	return info, nil
}

func (n *Names) deleteOwned(ctx context.Context, logical, name string) error {
	_, _, err := n.deleteOwnedRead(ctx, logical, name)
	return err
}

func (n *Names) deleteOwnedRead(ctx context.Context, logical, name string) (*jetstream.ConsumerInfo, bool, error) {
	info, err := n.info(ctx, logical, name)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	deleted, err := n.cfg.Server.Delete(ctx, name)
	return info, deleted, err
}

func (n *Names) adopt(ctx context.Context, sel Selection, info *jetstream.ConsumerInfo, operation Operation) (Selection, error) {
	if err := n.adoptable(ctx, sel, info); err != nil {
		n.observeErr(operation, err)
		return sel, stepError(sel.Logical, operation, sel.Record.Op.Candidate, err)
	}
	next, err := n.publish(ctx, sel, info, operation, OutcomeAdopted)
	if err == nil {
		n.found(ctx, info)
	}
	return next, err
}

// Takes says why the record's open operation does not take info as the consumer that it made:
// ErrUnexpectedConsumer where its create never asks for what stands. It judges no other consumer.
func (r Record) Takes(info *jetstream.ConsumerInfo) error {
	op, config := r.Op, info.Config
	if op == nil || info.Name != op.Candidate {
		return nil
	}
	var why string
	switch {
	case op.Native == NativeAll && config.DeliverPolicy != jetstream.DeliverAllPolicy:
		why = fmt.Sprintf("its deliver policy is %s, not the native first create's all", config.DeliverPolicy)
	case op.Native == NativeNew && config.DeliverPolicy != jetstream.DeliverNewPolicy:
		why = fmt.Sprintf("its deliver policy is %s, not the native first create's new", config.DeliverPolicy)
	case op.Native == "" && config.DeliverPolicy != jetstream.DeliverByStartSequencePolicy:
		why = fmt.Sprintf("its deliver policy is %s, not by start sequence", config.DeliverPolicy)
	case op.Native == "" && (config.OptStartSeq == 0 || r.Start > 0 && config.OptStartSeq > r.Start):
		why = fmt.Sprintf("it starts at %d, past the saved start %d", config.OptStartSeq, r.Start)
	}
	if why != "" {
		return fmt.Errorf("%w: %s %s", ErrUnexpectedConsumer, info.Name, why)
	}
	return nil
}

func (n *Names) adoptable(ctx context.Context, sel Selection, info *jetstream.ConsumerInfo) error {
	if err := sel.Record.Takes(info); err != nil {
		return err
	}
	if n.cfg.Adopt != nil {
		return n.cfg.Adopt(ctx, sel.Logical, info)
	}
	return nil
}
