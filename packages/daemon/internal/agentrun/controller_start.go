package agentrun

import (
	"context"
	"math/rand/v2"
	"slices"
	"strconv"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// controllerStartMessage is the ID of the controller's start in the journal. The key of the run names the generation, so
// each generation has a start of its own, and a launcher that starts again in the generation finds the one it owes.
func controllerStartMessage(run string) string { return "legion-controller-start/" + run }

// controllerStart gives the controller's start of this generation as an item, unless the journal has it in a
// conversation already. The runner of another role has none.
func (r *runner) controllerStart() []*item {
	if r.settings.Agent.Role != string(claim.RoleController) {
		return nil
	}
	id := controllerStartMessage(r.settings.Run + "/" + strconv.FormatUint(rand.Uint64(), 36)) // MUTANT M2: an ID of each launcher process.
	if r.journal.Message(id).State == journal.MessageStarted {
		return nil
	}
	return []*item{{id: id, blocks: []acp.ContentBlock{acp.TextBlock(shimwire.ControllerStartMessage)}, start: true}}
}

// unworded says that the item is the controller's start, and that the daemon has not said yet that the controller's
// session is registered.
func (r *runner) unworded(it *item) bool {
	return it.start && r.journal.Message(it.id).State == journal.MessageUnknown
}

// startWaits says that the controller's start waits for the daemon's word. Until then the runner starts no turn of its
// own, as the interrupted work or a new try: the controller's program refuses to work before its session is registered.
// The runner holds r.mu.
func (r *runner) startWaits() bool { return slices.ContainsFunc(r.items, r.unworded) }

// startOwed says that the controller's start goes in front of the prompt of a turn of the runner's own: the word came,
// and the start is in no turn, and was never sent or is not in the conversation. The runner holds r.mu.
func (r *runner) startOwed(it *item) bool {
	message := r.journal.Message(it.id)
	return it.start && !it.sought && message.State == journal.MessageOwed && (len(message.Sent) == 0 || it.absent == r.steps)
}

func (r *runner) ControllerStart(_ context.Context, conversation string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closing || conversation != r.conversation {
		return ErrStale
	}
	i := slices.IndexFunc(r.items, func(it *item) bool { return it.start })
	if i < 0 {
		return nil // The start went in before, or the agent is not the controller.
	}
	if err := r.failure(r.journal.Owe(r.items[i].id, legionacp.ActorLegion)); err != nil {
		return err
	}
	r.log.Info("the daemon says that the controller's session is registered, so its start goes in", "message", r.items[i].id)
	r.notify()
	return nil
}
