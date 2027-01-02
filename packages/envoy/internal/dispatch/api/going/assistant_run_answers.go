package going

import (
	"time"

	"github.com/sjawhar/envoy/dispatchops/assistantruns"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

func questionAnswer(question GoingRequest, withdrawn *time.Time) assistantruns.AssistantRun {
	return assistantruns.AssistantRun{
		Kind: assistantruns.KindQuestion, ID: question.ID, Words: question.Words, CreatedAt: question.CreatedAt,
		Question: &assistantruns.AssistantQuestion{Author: question.Author, Project: question.Project, EndsAt: question.EndsAt, WithdrawnAt: withdrawn},
	}
}

func runAnswer(run goingRunWithPlan) assistantruns.AssistantRun {
	return assistantruns.AssistantRun{
		Kind: assistantruns.KindRun, ID: run.ID, Words: run.Words, CreatedAt: run.CreatedAt,
		Run: &assistantruns.AssistantWork{
			Conversation: run.Conversation, Continues: run.Continues, Level: run.Level, Mode: run.Mode, Line: run.Line,
			State: run.State, StopReason: run.StopReason, Issues: run.Issues, Used: assistantruns.AssistantUsed(run.Used),
			FirstStepAt: run.FirstStepAt, FirstTextAt: run.FirstTextAt, FinishedAt: run.FinishedAt,
			Plan: planAnswer(run.Plan), Undoable: run.Undoable,
		},
	}
}

func planAnswer(plan *goingplan.Plan) *assistantruns.AssistantPlan {
	if plan == nil {
		return nil
	}
	rows := make([]assistantruns.AssistantPlanRow, len(plan.Rows))
	for i, row := range plan.Rows {
		rows[i] = assistantruns.AssistantPlanRow{
			Row: row.Number, Tool: row.Tool, Class: string(row.Class), State: row.State, Arguments: row.Arguments, Needs: row.Needs,
			Created: row.Created, Reason: row.Reason, Item: row.Item, Issue: row.Issue, Fields: row.Fields,
			Before: row.Before, After: row.After, Claim: (*assistantruns.AssistantPlanHolder)(row.Claim),
		}
	}
	return &assistantruns.AssistantPlan{
		Run: plan.Run, Plan: plan.Number, Mode: plan.Mode, State: plan.State, Summary: plan.Summary, Rows: rows,
		Version: plan.Version, Titles: plan.Titles,
	}
}

func reviewInput(review assistantruns.AssistantPlanReview) GoingReviewInput {
	ticks := make([]goingplan.Tick, len(review.Rows))
	for i, row := range review.Rows {
		ticks[i] = goingplan.Tick(row)
	}
	return GoingReviewInput{Decision: review.Decision, Plan: review.Plan, Version: review.Version, Rows: ticks}
}

func reversalAnswer(undone goingplan.Undo) assistantruns.AssistantReversal {
	lines := make([]assistantruns.AssistantReversalLine, len(undone.Lines))
	for i, line := range undone.Lines {
		fields := make([]assistantruns.AssistantReversalField, len(line.Fields))
		for j, field := range line.Fields {
			fields[j] = assistantruns.AssistantReversalField{
				Field: field.Field, OK: field.OK, By: (*assistantruns.AssistantReversalWriter)(field.By), Message: field.Message,
			}
		}
		lines[i] = assistantruns.AssistantReversalLine{Plan: line.Plan, Row: line.Row, Fields: fields}
	}
	return assistantruns.AssistantReversal{Run: undone.Run, Lines: lines}
}
