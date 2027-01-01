package calls

import (
	"context"
	"hash/fnv"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

const turnEvery = 10 * time.Minute

type inheritance struct {
	newest     map[string]uint64
	gaps       bool
	givenAgain bool
	read       []replaced
	look       map[string]bool
}

func (c *Calls) inherited(ctx context.Context, store *stores.Store, at lists.State) (inheritance, error) {
	out := inheritance{newest: map[string]uint64{}}
	read, err := c.settleReplaced(ctx, store, at, at.Record.Unfinished)
	if err != nil {
		return out, err
	}
	out.read = read
	now := c.settings.Clock.Now().UnixMilli()
	if out.look, err = looked(read, now); err != nil {
		return out, err
	}
	for _, each := range read {
		if out.look[each.Session] {
			continue
		}
		numbers, err := forms.Numbers(each.Session, each.At.Record)
		if err != nil {
			return out, err
		}
		out.newest[each.Session] = newestIn(each.At.State)
		out.gaps = out.gaps || len(numbers.Gaps) != 0
		out.givenAgain = out.givenAgain || givesSomeAgain(numbers) || canBringMore(numbers, true, now) && inTurn(at.Session, now)
	}
	return out, nil
}

func inTurn(session string, now int64) bool {
	id := fnv.New64a()
	_, _ = id.Write([]byte(session))
	every := turnEvery.Milliseconds()
	return (now+int64(id.Sum64()%uint64(every)))%every < contracts.SessionHeartbeat.Milliseconds()
}

func canBringMore(numbers mailrules.MailboxNumbers, replaced bool, now int64) bool {
	return numbers.MoveLost != 0 || len(numbers.MayComeLate(replaced, now)) != 0
}

func givesSomeAgain(numbers mailrules.MailboxNumbers) bool {
	return numbers.GivenAgain != nil || len(numbers.Late) != 0
}
