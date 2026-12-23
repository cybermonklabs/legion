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

// Owns is nil when info, a consumer a record of logical names, is logical's own: its metadata
// holds each pair the family's consumers carry (Config.Metadata), or it is logical's fixed name.
// Anything else is ErrMalformedRecord naming the consumer and the pair it lacks: a record that
// names another key's consumer is no record of logical's, however well formed, and nothing reads,
// binds, updates, adopts or deletes that consumer for logical. A family that reads a consumer's
// info again on its own, to correct or bind it, asks here too.
func (n *Names) Owns(logical string, info *jetstream.ConsumerInfo) error {
	if info.Name == n.fixed(logical) {
		return nil
	}
	for key, want := range n.metadata(logical) {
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

// deleteOwnedRead is deleteOwned answering the consumer's info it read, nil for one the server
// does not hold, and whether the server deleted it.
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
	return n.publish(ctx, sel, info, operation, OutcomeAdopted)
}

func (n *Names) adoptable(ctx context.Context, sel Selection, info *jetstream.ConsumerInfo) error {
	op, config := sel.Record.Op, info.Config
	var why string
	switch {
	case op.Native == NativeAll && config.DeliverPolicy != jetstream.DeliverAllPolicy:
		why = fmt.Sprintf("its deliver policy is %s, not the native first create's all", config.DeliverPolicy)
	case op.Native == NativeNew && config.DeliverPolicy != jetstream.DeliverNewPolicy:
		why = fmt.Sprintf("its deliver policy is %s, not the native first create's new", config.DeliverPolicy)
	case op.Native == "" && config.DeliverPolicy != jetstream.DeliverByStartSequencePolicy:
		why = fmt.Sprintf("its deliver policy is %s, not by start sequence", config.DeliverPolicy)
	case op.Native == "" && (config.OptStartSeq == 0 || sel.Record.Start > 0 && config.OptStartSeq > sel.Record.Start):
		why = fmt.Sprintf("it starts at %d, past the saved start %d", config.OptStartSeq, sel.Record.Start)
	}
	if why != "" {
		return fmt.Errorf("%w: %s %s", ErrUnexpectedConsumer, info.Name, why)
	}
	if n.cfg.Adopt != nil {
		return n.cfg.Adopt(ctx, sel.Logical, info)
	}
	return nil
}
