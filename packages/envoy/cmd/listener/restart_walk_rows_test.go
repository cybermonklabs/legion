package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const (
	thePassLooks        = "the pass looks"
	thePassStarts       = "the pass starts the relay"
	thePassKeeps        = "a pass keeps the consumer"
	thePassReplaces     = "a pass replaces the consumer, and its create is "
	theChangeIsHeard    = "the listener hears of the oldest change"
	theFirstStart       = "the relay starts first after the gain"
	theOtherReplaces    = "another process replaces the consumer"
	theOtherMakes       = "another process makes the consumer"
	theOtherFinishes    = "another process finishes the open operation"
	theConsumerVanishes = "the consumer vanishes"
	theBindingIsLost    = "the binding is lost"
	theBindingReturns   = "the binding returns with no other holder"
	theLoopHears        = "the relay loop hears of the binding"
	theLoopLists        = "the relay loop hears of the binding, and lists the consumers"
	theOldRunEnds       = "the stopped run ends"
	theOldPassLooks     = "the stopped run's pass looks"
	theSlowCreateBegins = "a registration answers before its create ends"
)

type walkRow struct {
	name   string
	modes  []walkMode
	events []string
}

var walkRows = []walkRow{
	{name: "the restart's first create is not landed, its next is refused, and another process finishes the replacement", modes: []walkMode{walkFresh}, events: []string{
		thePassReplaces + "not landed, and the next refused", thePassLooks, theOtherFinishes, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "the restart's create is refused, since another process was first", modes: []walkMode{walkFixed}, events: []string{
		thePassReplaces + "refused, another process was first", thePassLooks, thePassStarts, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "the restart's create is refused, and another process finishes the replacement", modes: []walkMode{walkFresh}, events: []string{
		thePassReplaces + "refused", thePassLooks, theOtherFinishes, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "the relay finds another process's consumer before a slow create's refusal lands", modes: []walkMode{walkFixed}, events: []string{
		theConsumerVanishes, theSlowCreateBegins, "the slow create ends: refused, another process was first", thePassKeeps, thePassLooks, thePassStarts, "the slow create lands: its repair finds the consumer",
	}},
	{name: "a slow create got no answer, and the consumer is another process's", modes: []walkMode{walkFixed}, events: []string{
		theConsumerVanishes, theSlowCreateBegins, "the slow create ends: unanswered, another process's consumer of another start read back", "the slow create lands: its repair finds the consumer", thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "a slow create's consumer is replaced before it lands, and the relay finds the new one first", modes: []walkMode{walkFixed}, events: []string{
		theConsumerVanishes, theSlowCreateBegins, "the slow create ends: answered", theOtherReplaces, thePassKeeps, thePassLooks, thePassStarts, "the slow create lands: its repair finds the consumer",
	}},
	{name: "a registration finds the listed consumer and fails before the relay starts", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		theOtherReplaces, theBindingIsLost, theBindingReturns, theLoopLists, "a registration finds the consumer, and fails", theFirstStart, thePassLooks, thePassStarts, theOtherReplaces, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "a registration finds none and fails before the relay starts on an older list", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		theBindingIsLost, theBindingReturns, theLoopLists, theConsumerVanishes, "a registration fails before its create", theFirstStart, thePassStarts, "a pass finds none", thePassLooks, theOtherMakes, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "the same after another holder of the binding", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		theBindingIsLost, "the binding returns after another holder", theLoopLists, theConsumerVanishes, "a registration fails before its create", theFirstStart, thePassStarts, "a pass finds none", thePassLooks, theOtherMakes, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "the session moves away and back between the restart's create and its look", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		thePassReplaces + "answered, its stream unconfirmed", "the session moves away", thePassLooks, theChangeIsHeard, "another process of the machine brings the session back", theChangeIsHeard, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "a new run takes the relay over before another process makes the consumer", modes: []walkMode{walkFixed}, events: []string{
		thePassReplaces + "refused", thePassLooks, "a new run takes the relay over", theOtherMakes, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "a new run takes the relay over before another process finishes the replacement", modes: []walkMode{walkFresh}, events: []string{
		thePassReplaces + "refused", thePassLooks, "a new run takes the relay over", theOtherFinishes, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "a read gives the replacement up, and then the consumer goes", modes: []walkMode{walkFresh}, events: []string{
		thePassReplaces + "refused", thePassLooks, "another process gives the open operation up", theConsumerVanishes, "a registration creates, and that is answered",
	}},
	{name: "the replacement is given up at the consumer limit", modes: []walkMode{walkFresh}, events: []string{
		thePassReplaces + "refused at the consumer limit, the old consumer deleted", thePassLooks, "another process gives the open operation up", "a pass finds none", thePassLooks, "a registration creates, and that is answered",
	}},
	{name: "the restart loses its reservation", modes: []walkMode{walkFresh}, events: []string{
		"a pass replaces the consumer, and its delete never comes, since another process reserved the name first", thePassLooks, thePassStarts,
	}},
	{name: "the gap of a create with no answer is told once", modes: []walkMode{walkFixed}, events: []string{
		thePassReplaces + "landed and unanswered", thePassLooks, thePassKeeps, thePassLooks, thePassStarts, "a frame tells the gap", theOtherReplaces, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "the restart's answered consumer is replaced before a look", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		thePassReplaces + "answered", "the session ends", thePassLooks, theOtherReplaces, theChangeIsHeard, "the delete lands",
	}},
	{name: "a delete with no answer lands after the next pass kept the consumer", modes: []walkMode{walkFixed}, events: []string{
		"a pass replaces the consumer, and its delete gets no answer and has not landed", thePassLooks, thePassKeeps, thePassLooks, thePassStarts, "the unanswered delete lands late", "a pass finds none", thePassLooks, "a registration creates, and that is answered",
	}},
	{name: "a replacement did not happen, and another process replaces the consumer later", modes: []walkMode{walkFixed}, events: []string{
		"a pass replaces the consumer, and its delete gets no answer and has not landed", thePassLooks, thePassKeeps, thePassLooks, thePassStarts, theOtherReplaces, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "the restart's answered consumer is replaced while the session is away", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		thePassReplaces + "answered", "the session moves away", thePassLooks, "the pass cannot settle the filter, and starts nothing", theChangeIsHeard, theOtherReplaces, "another process of the machine brings the session back", theChangeIsHeard, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "a registration finished our replacement, and another process's is finished by us", modes: []walkMode{walkFresh}, events: []string{
		thePassReplaces + "refused", thePassLooks, "a registration creates, and that is answered, and its entry is not written", "another process begins an operation and stops", "a registration creates, and that is answered",
	}},
	{name: "a session comes back with no consumer, and the relay looks before it has one", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		"the session ends", theChangeIsHeard, "the relay loop reads the session", "the delete lands", "another process of the machine brings the session back", theChangeIsHeard,
		"the relay loop reads the session", "a pass finds none", thePassLooks, "a registration creates, and that is answered",
	}},
	{name: "the session ends and registers again while the relay runs on", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		"the session ends", "a registration finds the consumer", theOtherReplaces, "a registration finds the consumer",
	}},
	{name: "the repair after a delete loses its reservation", modes: []walkMode{walkFresh}, events: []string{
		"the session ends", theChangeIsHeard, "the delete lands, another process brings the session back, and the repair's create is never sent, since another process reserved the name first",
	}},
	{name: "a delete was never sent, and the consumer goes", modes: []walkMode{walkFixed}, events: []string{
		"a pass replaces the consumer, and its delete is not made", thePassLooks, theConsumerVanishes, "a pass creates, and that is answered", thePassLooks, thePassStarts,
	}},
	{name: "the next relay begins before the old one's run returns", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		thePassReplaces + "refused", thePassLooks, "a registration creates, and that is answered", theBindingIsLost, theBindingReturns, theLoopHears,
		thePassKeeps, thePassLooks, thePassStarts, theOldRunEnds,
	}},
	{name: "the next relay passes while the old one's pass is in hand", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		thePassReplaces + "answered", theBindingIsLost, theLoopHears, theBindingReturns, theLoopHears, theOldPassLooks,
		thePassKeeps, thePassLooks, "the stopped run's pass starts the relay", theOldRunEnds, thePassStarts,
	}},
	{name: "the relay starts on the gain's list while a slow create is in flight", modes: []walkMode{walkFixed}, events: []string{
		theConsumerVanishes, theSlowCreateBegins, theOtherMakes, theBindingIsLost, theBindingReturns, theLoopLists, theFirstStart, thePassLooks, thePassStarts,
		"the slow create ends: refused, another process was first", "the slow create lands: its repair finds the consumer",
	}},
	{name: "the relay finds none, and finishes another process's create", modes: []walkMode{walkFresh}, events: []string{
		theConsumerVanishes, "another process begins an operation and stops", "a pass creates, and that is answered", thePassLooks, thePassStarts,
	}},
	{name: "a failed registration's create outlasts a change that the listener hears late", modes: []walkMode{walkFixed}, events: []string{
		"the session moves away", "another process of the machine brings the session back", theBindingIsLost, "the binding returns after another holder", theLoopLists,
		theConsumerVanishes, "a registration creates, and that is unanswered and not landed", theChangeIsHeard, theFirstStart, "the unanswered create lands late",
	}},
	{name: "a look outlasts a change that the listener hears after it", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		"the session moves away", "another process of the machine brings the session back", thePassKeeps, thePassLooks, thePassStarts,
		theChangeIsHeard, theOtherReplaces, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "the listener hears of the session's end once the session is back", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		"the session ends", "another process of the machine brings the session back", theChangeIsHeard,
		theOtherReplaces, "a registration finds the consumer", theOtherReplaces, "a registration finds the consumer",
	}},
	{name: "the pass of a replaced run looks after the next relay began", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		thePassReplaces + "answered", "a new run takes the relay over", theBindingIsLost, theLoopHears, theBindingReturns, theLoopHears,
		theOldPassLooks, "the stopped run's pass cannot settle the filter, and starts nothing", theOldRunEnds, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "a registration finishes another process's delete of the ended session's consumer", modes: []walkMode{walkFresh}, events: []string{
		"the session ends", theChangeIsHeard, "another process reserves the consumer's delete and stops", "a registration creates, and that is answered",
	}},
	{name: "a replacement does not explain the consumer that it set out to replace", modes: []walkMode{walkFixed}, events: []string{
		theBindingIsLost, theOtherReplaces, "a pass replaces the consumer, and its delete gets no answer and has not landed", thePassLooks,
	}},
	{name: "a replacement of a consumer that no look found leaves the one before it", modes: []walkMode{walkFixed}, events: []string{
		thePassReplaces + "refused", thePassLooks, theOtherMakes, theBindingIsLost, "a pass replaces the consumer, and its delete gets no answer and has not landed", thePassLooks,
	}},
	{name: "the relay's replacement is refused twice, and made by the third pass", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		thePassReplaces + "refused", thePassLooks, "a pass creates, and that is refused", thePassLooks, "a pass creates, and that is answered", thePassLooks, thePassStarts,
	}},
	{name: "the relay's replacement is refused twice and then made, and another process replaces that consumer unseen", modes: []walkMode{walkFixed}, events: []string{
		thePassReplaces + "refused", thePassLooks, "a pass creates, and that is refused", thePassLooks, "a pass creates, and that is answered",
		theBindingIsLost, thePassLooks, thePassStarts, theOtherReplaces, theBindingReturns, theLoopHears, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "a relay takes a session over, finds none and fails, and makes the consumer later", modes: []walkMode{walkFresh}, events: []string{
		theConsumerVanishes, theBindingIsLost, "the binding returns after another holder", theLoopHears, "another process begins an operation and stops",
		"a pass creates, and that is refused", thePassLooks, "a pass creates, and that is answered", thePassLooks, thePassStarts,
	}},
	{name: "a relay takes a session over with its restart's start kept, fails, and makes the consumer later", modes: []walkMode{walkFixed}, events: []string{
		thePassReplaces + "refused", thePassLooks, theBindingIsLost, "the binding returns after another holder", theLoopHears,
		"a pass creates, and that is refused", thePassLooks, "a pass creates, and that is answered", thePassLooks, thePassStarts,
	}},
	{name: "a look at a session that the listener forgot leaves no replacement", modes: []walkMode{walkFixed}, events: []string{
		thePassReplaces + "refused", "the session moves away", theChangeIsHeard, thePassLooks, "another process of the machine brings the session back",
		"a pass creates, and that is landed and unanswered",
	}},
	{name: "a relay starts on the consumer of its oldest create with no answer", modes: []walkMode{walkFresh}, events: []string{
		thePassReplaces + "unanswered, its consumer read back", theBindingIsLost, thePassLooks,
		thePassReplaces + "not landed, and neither is the next", thePassLooks, "a pass creates, and that is not landed, and neither is the next", thePassLooks,
		"another process gives the open operation up", thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "a relay starts on the consumer of its oldest create, which another process adopted and began to replace", modes: []walkMode{walkFresh}, events: []string{
		thePassReplaces + "landed and unanswered", thePassLooks, theOtherFinishes, "another process begins an operation and stops",
		"a pass creates, and that is not landed, and neither is the next", thePassLooks,
		"a pass creates, and that is not landed, and neither is the next", thePassLooks,
		"another process gives the open operation up", thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "a relay starts on the consumer of a repair's create, which another process adopted and began to replace", modes: []walkMode{walkFresh}, events: []string{
		theConsumerVanishes, "a repair creates, and that is landed and unanswered", theOtherFinishes,
		"another process begins an operation and stops",
		"a pass creates, and that is not landed, and neither is the next", thePassLooks,
		"a pass creates, and that is not landed, and neither is the next", thePassLooks,
		"another process gives the open operation up", thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "a relay starts on the consumer of its earlier run's create, which another process adopted and began to replace", modes: []walkMode{walkFresh}, events: []string{
		theConsumerVanishes, "another process begins an operation and stops", "a pass creates, and that is landed and unanswered", thePassLooks, theOtherFinishes, "a new run takes the relay over",
		"another process begins an operation and stops",
		"a pass creates, and that is not landed, and neither is the next", thePassLooks,
		"a pass creates, and that is not landed, and neither is the next", thePassLooks,
		"another process gives the open operation up", thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "a relay starts after the next one began, which never starts", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		thePassKeeps, thePassLooks, theBindingIsLost, theLoopHears, theBindingReturns, theLoopHears, theOtherReplaces, "a registration finds the consumer",
		"the stopped run's pass starts the relay", theOldRunEnds,
	}},
	{name: "a relay that never started ends after the next one started", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		theBindingIsLost, theLoopHears, theOldRunEnds, theBindingReturns, theLoopHears, thePassReplaces + "answered", thePassLooks,
		theBindingIsLost, theLoopHears, theBindingReturns, theLoopHears, "the stopped run's pass cannot settle the filter, and starts nothing",
		thePassKeeps, thePassLooks, thePassStarts, theOldRunEnds,
	}},
	{name: "a count that no relay owes outlasts the session's end", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		theBindingIsLost, theLoopHears, theOldRunEnds, theOtherReplaces, theBindingReturns, "a registration finds the consumer",
		"the session ends", theChangeIsHeard, "another process of the machine brings the session back", "a registration finds the consumer", theLoopHears, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "a create with no answer lands after the relay starts first and finds none", modes: []walkMode{walkFixed}, events: []string{
		theBindingIsLost, "the binding returns after another holder", theLoopLists, theConsumerVanishes, "a registration creates, and that is unanswered and not landed", theFirstStart, "the unanswered create lands late",
	}},
	{name: "another process begins an operation after the restart's answered create, and a later pass creates", modes: []walkMode{walkFresh}, events: []string{
		thePassReplaces + "answered, and the write that records it got no answer", thePassLooks, "another process begins an operation and stops", "a registration creates, and that is not landed, and neither is the next", "a pass creates, and that is not landed, and the next answered", thePassLooks,
	}},
	{name: "a later run begins a replacement after the first one's create was answered", modes: []walkMode{walkFresh}, events: []string{
		thePassReplaces + "answered, and the write that records it got no answer", thePassLooks, "a new run takes the relay over", "a pass replaces the consumer, and its delete never comes, since the reservation got no answer", theBindingIsLost,
	}},
	{name: "a gap is told, and the session comes back to the same relay", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		thePassReplaces + "answered", "the session moves away", thePassLooks, thePassStarts, "a frame tells the gap", "another process of the machine brings the session back", thePassKeeps, thePassLooks, thePassStarts,
	}},
}

func (w *walk) playsRow(row walkRow) (wrong []string) {
	for _, name := range row.events {
		events := w.events()
		at := slices.IndexFunc(events, func(event walkEvent) bool { return event.name == name })
		if at < 0 {
			return []string{fmt.Sprintf("the walk cannot play %q here", name)}
		}
		if wrong = w.plays(events[at]); len(wrong) > 0 {
			return append([]string{name}, wrong...)
		}
	}
	return nil
}

func TestTheRestartCountInEachNamedOrder(t *testing.T) {
	t.Parallel()
	for _, row := range walkRows {
		for _, mode := range row.modes {
			t.Run(row.name+", names "+string(mode), func(t *testing.T) {
				t.Parallel()
				for _, closing := range closings {
					w, wrong := newWalk(mode)
					if len(wrong) > 0 {
						t.Fatalf("the relay's first pass: %s", strings.Join(wrong, "; "))
					}
					if wrong := w.playsRow(row); len(wrong) > 0 {
						t.Fatal(strings.Join(wrong, "; "))
					}
					if wrong := w.closes(closing.end, closing.then); len(wrong) > 0 {
						t.Fatalf("%s: %s", closing.name, strings.Join(wrong, "; "))
					}
				}
			})
		}
	}
}
