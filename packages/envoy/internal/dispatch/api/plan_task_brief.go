package api

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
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
