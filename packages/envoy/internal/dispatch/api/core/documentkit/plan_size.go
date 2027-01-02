package documentkit

import (
	"log/slog"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/plansize"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// PlanSizeOf measures the plan_task blocks of the document whose reference key is refKey, from
// its blocks with their byte ranges in its canonical markdown. A need counts as an edge only where
// it names a task of this document other than the task itself. It answers nil for a document that
// holds no plan_task block.
func PlanSizeOf(refKey string, blocks []pmdoc.BlockOffset) *displaymodel.PlanSize {
	var tasks []plansize.Task
	for _, block := range blocks {
		if block.Type != "plan_task" {
			continue
		}
		task := plansize.Task{ID: block.ID, Bytes: block.To - block.From}
		for _, attribute := range block.Attributes {
			if attribute.Name != "needs" {
				continue
			}
			for _, need := range strings.Fields(attribute.Value) {
				if target, ok := text.CanonicalBlockRef(need); ok && graphstore.ArtifactRefKey(target.IssueKey, target.Project, target.Session, target.ID) == refKey {
					task.Needs = append(task.Needs, target.Block)
				}
			}
		}
		tasks = append(tasks, task)
	}
	if len(tasks) == 0 {
		return nil
	}
	return planSizeView(plansize.Measure(tasks))
}

// PlanSizeFor is PlanSizeOf for a document written as markdown, from the tree the write read back
// where it has one. It renders the tree only where it holds a plan_task block.
func PlanSizeFor(refKey string, readBack *pmdoc.Node, markdown string) *displaymodel.PlanSize {
	tree := readBack
	if tree == nil {
		parsed, err := pmdoc.ParseRendering(markdown)
		if err != nil {
			slog.Warn("dispatch: plan size omitted", "error", docs.LoggedError(err))
			return nil
		}
		tree = parsed
	}
	planned := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		planned = planned || node.Type == "plan_task"
		return !planned
	})
	if !planned {
		return nil
	}
	_, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		slog.Warn("dispatch: plan size omitted", "error", docs.LoggedError(err))
		return nil
	}
	return PlanSizeOf(refKey, offsets)
}

func planSizeView(size plansize.Size) *displaymodel.PlanSize {
	view := &displaymodel.PlanSize{Tasks: make([]displaymodel.PlanTaskSize, len(size.Tasks)), Tokens: size.Tokens}
	for index, task := range size.Tasks {
		view.Tasks[index] = displaymodel.PlanTaskSize{ID: task.ID, Tokens: task.Tokens}
	}
	if cut := size.Cut; cut != nil {
		view.Cut = &displaymodel.PlanCut{
			Needs: cut.Needs, Proved: cut.Proved,
			A: displaymodel.PlanCutPart{Tasks: cut.A.Tasks, Tokens: cut.A.Tokens},
			B: displaymodel.PlanCutPart{Tasks: cut.B.Tasks, Tokens: cut.B.Tokens},
		}
	}
	return view
}
