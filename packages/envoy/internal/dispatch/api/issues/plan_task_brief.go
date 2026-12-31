package issues

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func bindPlanTaskBriefs(markdown, document string, blocks []model.ArtifactBlock, byID map[string]model.ArtifactBlock, tasks []workflowstore.PlanTask) error {
	prompts := make(map[string]*string)
	for _, block := range blocks {
		if block.Type == "plan_role" {
			prompts[block.ID] = new(planBlockBody(markdown, block))
		}
	}
	details := retainedPlanTaskBlocks(document, blocks, tasks)
	for i := range tasks {
		task := &tasks[i]
		pieces := append([]model.ArtifactBlock{byID[task.ID]}, details[task.ID]...)
		var body, skills, docs []string
		for _, piece := range pieces {
			pieceBody := planBlockBody(markdown, piece)
			if pieceBody != "" {
				body = append(body, pieceBody)
			}
			if err := appendTaskGuidance(piece, pieceBody, &skills, &docs); err != nil {
				return err
			}
		}
		task.Text = strings.Join(body, "\n\n")
		task.Guidance = model.PlanTaskGuidance{Skills: strings.Join(skills, "\n"), Docs: strings.Join(docs, "\n")}
		task.RolePrompt = prompts[task.Role]
	}
	return nil
}

func (s *Server) importedPlanText(ctx context.Context, q core.Queryer, issue string, held *workflowstore.Plan, document workflowstore.PlanDocument, imported []byte) ([]workflowstore.PlanTask, error) {
	ref, oldMarkdown, oldBlocks, err := s.readPlanTaskBlocks(ctx, q, issue, *held.Document)
	if err != nil {
		return nil, err
	}
	_, markdown, blocks, err := s.readPlanTaskBlocks(ctx, q, issue, document)
	if err != nil {
		return nil, err
	}
	if len(oldBlocks) != len(blocks) {
		return nil, importedPlanStructureChanged()
	}
	before, after := make(map[string]model.ArtifactBlock), make(map[string]model.ArtifactBlock)
	for i, old := range oldBlocks {
		next := blocks[i]
		if old.ID != next.ID || old.BlockID != next.BlockID || old.Type != next.Type || !reflect.DeepEqual(old.Attributes, next.Attributes) {
			return nil, importedPlanStructureChanged()
		}
		if old.Type == "plan_task" {
			for _, attribute := range old.Attributes {
				if attribute.Name == "role" {
					return nil, importedPlanStructureChanged()
				}
			}
			before[old.ID], after[next.ID] = old, next
		} else if planBlockBody(oldMarkdown, old) != planBlockBody(markdown, next) {
			return nil, importedPlanStructureChanged()
		}
	}
	legacyIDs, err := importedTaskDocumentIDs(ctx, q, issue, held, before, imported)
	if err != nil {
		return nil, err
	}
	oldBriefs := slices.Clone(held.Tasks)
	for i, task := range held.Tasks {
		oldBriefs[i].ID = legacyIDs[task.ID]
	}
	newBriefs := slices.Clone(oldBriefs)
	if err := bindPlanTaskBriefs(oldMarkdown, ref, oldBlocks, before, oldBriefs); err != nil {
		return nil, err
	}
	if err := bindPlanTaskBriefs(markdown, ref, blocks, after, newBriefs); err != nil {
		return nil, err
	}
	tasks := slices.Clone(held.Tasks)
	changed := false
	for i, next := range newBriefs {
		old := oldBriefs[i]
		if old.Text == next.Text && old.Guidance == next.Guidance {
			continue
		}
		if held.FixedGroup() && (old.ID != "default" || old.Guidance != next.Guidance) {
			return nil, core.Errorf(apicode.PlanInput, "the recorded plan experiment allows only the default work task's text to change")
		}
		task := &tasks[i]
		if old.Text != next.Text {
			switch {
			case task.Text == "", task.Text == old.Text, task.Text == planBlockBody(oldMarkdown, before[old.ID]):
				task.Text = next.Text
			case old.Text != "" && strings.Count(task.Text, old.Text) == 1:
				task.Text = strings.Replace(task.Text, old.Text, next.Text, 1)
			default:
				return nil, core.Errorf(apicode.PlanInput, "converted task %s has retained instructions outside its selected brief", task.ID)
			}
		}
		task.Guidance = next.Guidance
		changed = true
	}
	if !changed {
		return nil, core.Errorf(apicode.PlanInput, "no converted task instructions changed")
	}
	return tasks, nil
}

func importedPlanStructureChanged() error {
	return core.Errorf(apicode.PlanInput, "an imported plan edit can change only task text")
}

func importedTaskDocumentIDs(ctx context.Context, q core.Queryer, issue string, held *workflowstore.Plan, blocks map[string]model.ArtifactBlock, imported []byte) (map[string]string, error) {
	var attempts []workflowstore.TaskImportAttempt
	if err := json.Unmarshal(imported, &attempts); err != nil {
		return nil, err
	}
	ids := make(map[string]string, len(held.Tasks))
	for _, attempt := range attempts {
		if _, found := blocks[attempt.LegacyTask]; found {
			ids[attempt.Task] = attempt.LegacyTask
		}
	}
	var unbound []string
	for _, task := range held.Tasks {
		if _, found := blocks[task.ID]; found {
			ids[task.ID] = task.ID
		} else if ids[task.ID] == "" {
			unbound = append(unbound, task.ID)
		}
	}
	if len(unbound) == 0 {
		return ids, nil
	}
	names := make([]string, 0, len(blocks))
	for name := range blocks {
		names = append(names, name)
	}
	// Extra positional steps used this identity even if they had never started at import.
	rows, err := q.Query(ctx, `select id, legacy_task from (
		select 'converted-' || md5(jsonb_build_array($1::text, $2::bigint, legacy_task, position)::text) as id, legacy_task
		from unnest($3::text[]) as names(legacy_task)
		cross join generate_series(1, $4::int) as positions(position)
	) as aliases where id = any($5::text[])`, issue, held.Generation, names, len(held.Tasks), unbound)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		ids[id] = name
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, task := range unbound {
		if ids[task] == "" {
			return nil, core.Errorf(apicode.PlanInput, "converted task %s has no block in the selected plan document", task)
		}
	}
	return ids, nil
}

func retainedPlanTaskBlocks(document string, blocks []model.ArtifactBlock, tasks []workflowstore.PlanTask) map[string][]model.ArtifactBlock {
	parents := make(map[string]string)
	for _, block := range blocks {
		if block.Type != "plan_task" {
			continue
		}
		var parent string
		var runnable bool
		for _, attribute := range block.Attributes {
			switch attribute.Name {
			case "parent":
				if ref, ok := text.CanonicalBlockRef(attribute.Value); ok && ref.IssueKey+"/"+ref.ID == document {
					parent = ref.Block
				}
			case "role", "steps", "owner", "issue":
				runnable = runnable || attribute.Value != ""
			}
		}
		if parent != "" && !runnable {
			parents[block.ID] = parent
		}
	}
	owner := make(map[string]string, len(tasks)+len(parents))
	for _, task := range tasks {
		owner[task.ID] = task.ID
	}
	var ownerOf func(string) string
	ownerOf = func(id string) string {
		if held, found := owner[id]; found {
			return held
		}
		owner[id] = ""
		if parent := parents[id]; parent != "" {
			owner[id] = ownerOf(parent)
		}
		return owner[id]
	}
	details := make(map[string][]model.ArtifactBlock)
	for _, block := range blocks {
		if block.Type != "plan_task" || parents[block.ID] == "" {
			continue
		}
		if task := ownerOf(block.ID); task != "" && task != block.ID {
			details[task] = append(details[task], block)
		}
	}
	return details
}

func planBlockBody(markdown string, block model.ArtifactBlock) string {
	rendered := markdown[block.From:block.To]
	start := strings.IndexByte(rendered, '\n')
	end := strings.LastIndexByte(rendered, '\n')
	if start >= end {
		return ""
	}
	return rendered[start+1 : end]
}

func appendTaskGuidance(block model.ArtifactBlock, body string, skills, docs *[]string) error {
	for _, attribute := range block.Attributes {
		var destination *[]string
		switch attribute.Name {
		case "skills":
			destination = skills
		case "docs":
			destination = docs
		default:
			continue
		}
		var entries []string
		if err := json.Unmarshal([]byte(attribute.Value), &entries); err != nil {
			return fmt.Errorf("read %s guidance for plan block %s: %w", attribute.Name, block.ID, err)
		}
		*destination = append(*destination, entries...)
	}
	for line := range strings.Lines(body) {
		label, guidance, found := strings.Cut(strings.TrimSpace(line), ":")
		guidance = strings.TrimSpace(guidance)
		if !found || guidance == "" {
			continue
		}
		switch label {
		case "Skills":
			*skills = append(*skills, guidance)
		case "Docs":
			*docs = append(*docs, guidance)
		}
	}
	return nil
}
