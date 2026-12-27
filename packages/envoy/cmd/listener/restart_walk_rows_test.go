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
	theBindingReturns   = "the binding returns with no other holder, and the consumers are listed"
	theSlowCreateBegins = "a registration answers before its create ends"
)

type walkRow struct {
	name   string
	modes  []walkMode
	events []string
}

// Each row is an order that the listener once got wrong, or that a repair could get wrong again.
var walkRows = []walkRow{
	{name: "the restart's first create is not landed, its next is refused, and another process finishes the replacement", modes: []walkMode{walkFresh}, events: []string{
		thePassReplaces + "not landed, and the next refused", thePassLooks, theOtherFinishes, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "the restart's create is refused, since another process was first", modes: []walkMode{walkFixed}, events: []string{
		thePassReplaces + "refused, another process was first", thePassLooks, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "the restart's create is refused, and another process finishes the replacement", modes: []walkMode{walkFresh}, events: []string{
		thePassReplaces + "refused", thePassLooks, theOtherFinishes, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "the relay finds another process's consumer before a slow create's refusal lands", modes: []walkMode{walkFixed}, events: []string{
		theConsumerVanishes, theSlowCreateBegins, "the slow create ends: refused, another process was first", thePassKeeps, thePassLooks, thePassStarts, "the slow create lands",
	}},
	{name: "a slow create got no answer, and the consumer is another process's", modes: []walkMode{walkFixed}, events: []string{
		theConsumerVanishes, theSlowCreateBegins, "the slow create ends: unanswered, another process's consumer of another start read back", "the slow create lands", thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "a slow create's consumer is replaced before it lands, and the relay finds the new one first", modes: []walkMode{walkFixed}, events: []string{
		theConsumerVanishes, theSlowCreateBegins, "the slow create ends: answered", theOtherReplaces, thePassKeeps, thePassLooks, thePassStarts, "the slow create lands",
	}},
	{name: "a registration finds the listed consumer and fails before the relay starts", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		theOtherReplaces, theBindingIsLost, theBindingReturns, "a registration finds the consumer, and fails", theFirstStart, thePassLooks, thePassStarts, theOtherReplaces, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "a registration finds none and fails before the relay starts on an older list", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		theBindingIsLost, theBindingReturns, theConsumerVanishes, "a registration fails before its create", theFirstStart, thePassLooks, theOtherMakes, thePassKeeps, thePassLooks, thePassStarts,
	}},
	{name: "the same after another holder of the binding", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		theBindingIsLost, "the binding returns after another holder, and the consumers are listed", theConsumerVanishes, "a registration fails before its create", theFirstStart, thePassLooks, theOtherMakes, thePassKeeps, thePassLooks, thePassStarts,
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
	{name: "the session bucket is made again while the relay runs on", modes: []walkMode{walkFixed, walkFresh}, events: []string{
		"the session bucket is made again without the session", "a registration finds the consumer", theOtherReplaces, "a registration finds the consumer",
	}},
	{name: "the repair after a delete loses its reservation", modes: []walkMode{walkFresh}, events: []string{
		"the session ends", theChangeIsHeard, "the delete lands, another process brings the session back, and the repair's create is never sent, since another process reserved the name first",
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
					w := newWalk(mode)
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
