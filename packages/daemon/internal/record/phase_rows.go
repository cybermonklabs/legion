package record

import (
	"fmt"
	"maps"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func RoleRowAt(rows []PhaseRow, role claim.Role, task string, at TaskPlace, steps []PlanStep, merges bool, standsIn phase.Phase) (row PhaseRow, place int, found RowFound) {
	placed, ok := roleTaskPlace(role, task, at, steps, merges, standsIn)
	if !ok {
		row = RoleRowOfNoStep(rows, role)
		return row, 0, RowNow
	}
	row, found = StepRowOf(rows, role, task, placed.Position)
	return row, placed.Position, found
}

func RunPlaceAt(role claim.Role, task string, at TaskPlace, steps []PlanStep, merges bool, standsIn phase.Phase) (StepPlace, bool) {
	placed, ok := roleTaskPlace(role, task, at, steps, merges, standsIn)
	if !ok {
		return StepPlace{}, false
	}
	return placed.StepPlace(task), true
}

func roleTaskPlace(role claim.Role, task string, at TaskPlace, steps []PlanStep, merges bool, standsIn phase.Phase) (TaskPlace, bool) {
	if task == "" {
		return TaskPlace{}, false
	}
	if at.Kind == "" {
		at, _ = PlaceOn(Line(steps, merges), standsIn)
	}
	return rolePlace(role, at, steps, merges)
}

func PhaseRowAt(rows []PhaseRow, role claim.Role, task string, at TaskPlace, steps []PlanStep, merges bool, standsIn phase.Phase) PhaseRow {
	row, _, _ := RoleRowAt(rows, role, task, at, steps, merges, standsIn)
	return row
}

type RowFound int

const (
	RowOfTheStep RowFound = iota
	RowOfNoStep
	NoRowOfTheStep
	RowNow
)

func StepRowOf(rows []PhaseRow, role claim.Role, task string, place int) (PhaseRow, RowFound) {
	noStep := -1
	for i, row := range rows {
		switch {
		case row.Role != role:
		case row.StepTask == task && row.StepPlace == place:
			return row, RowOfTheStep
		case row.StepTask == "" && row.StepPlace == 0 && noStep < 0:
			noStep = i
		}
	}
	if noStep >= 0 {
		return rows[noStep], RowOfNoStep
	}
	return PhaseRow{Role: role, StepTask: task, StepPlace: place}, NoRowOfTheStep
}

func reviewOwner(project string, row PhaseRow) (claim.Token, error) {
	of, valid := row.Claim.Project()
	issue, _ := row.Claim.IssueKey()
	if !valid || of != project || issue != row.Issue {
		return "", fmt.Errorf("review history of %s's %s at task %s step %d: claim %q is not an explicit owner on this issue in project %s",
			row.Issue, row.Role, row.StepTask, row.StepPlace, row.Claim, project)
	}
	return row.Claim, nil
}

func ReviewHistory(project string, row PhaseRow) (map[claim.Token]ReviewRead, error) {
	if len(row.Reviews) != 0 || row.ReviewedHead == "" {
		return maps.Clone(row.Reviews), nil
	}
	if row.Claim != "" {
		if _, err := reviewOwner(project, row); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func RecordReview(project string, row *PhaseRow, head string) error {
	agent, err := reviewOwner(project, *row)
	if err != nil {
		return err
	}
	history, err := ReviewHistory(project, *row)
	if err != nil {
		return err
	}
	if history == nil {
		history = make(map[claim.Token]ReviewRead, 1)
	}
	history[agent] = ReviewRead{Head: head, Entry: row.Entry}
	row.Reviews, row.ReviewedHead = history, head
	return nil
}

func LatestReview(project string, rows []PhaseRow, row PhaseRow, agent claim.Token) (ReviewRead, error) {
	var newest ReviewRead
	err := reviewsOnTask(project, rows, row, func(token claim.Token, read ReviewRead) {
		if token == agent && (read.Entry > newest.Entry || newest.Head == "") {
			newest = read
		}
	})
	return newest, err
}

func AnotherAgentsReview(project string, rows []PhaseRow, row PhaseRow) (string, error) {
	if row.ReviewedHead != "" || row.StepTask == "" {
		return "", nil
	}
	agent, err := reviewOwner(project, row)
	if err != nil {
		return "", err
	}
	var newest ReviewRead
	var owner claim.Token
	err = reviewsOnTask(project, rows, row, func(token claim.Token, read ReviewRead) {
		if token != agent && (newest.Head == "" || read.Entry > newest.Entry || read.Entry == newest.Entry && token > owner) {
			newest, owner = read, token
		}
	})
	return newest.Head, err
}

func reviewsOnTask(project string, rows []PhaseRow, row PhaseRow, visit func(claim.Token, ReviewRead)) error {
	for _, other := range rows {
		if other.Issue != row.Issue || other.Role != row.Role || other.StepTask != row.StepTask || other.StepPlace == row.StepPlace {
			continue
		}
		if err := reviewsAtPlace(project, other, visit); err != nil {
			return err
		}
	}
	return reviewsAtPlace(project, row, visit)
}

func reviewsAtPlace(project string, row PhaseRow, visit func(claim.Token, ReviewRead)) error {
	if len(row.Reviews) == 0 && row.ReviewedHead != "" && row.Claim != "" {
		if _, err := reviewOwner(project, row); err != nil {
			return err
		}
	}
	for token, read := range row.Reviews {
		if read.Head != "" {
			visit(token, read)
		}
	}
	return nil
}

func rolePlace(role claim.Role, at TaskPlace, steps []PlanStep, merges bool) (TaskPlace, bool) {
	near := nearest{rank: at.Rank()}
	for _, step := range steps {
		if claim.Role(step.Role) == role {
			near.see(TaskPlace{Kind: PlaceStep, Position: step.Position})
		}
	}
	if merges {
		if role == PlaceRole(PlaceRetro, PlanStep{}) {
			near.see(TaskPlace{Kind: PlaceRetro})
		}
		if role == PlaceRole(PlaceMerge, PlanStep{}) {
			near.see(TaskPlace{Kind: PlaceMerge})
		}
	}
	return near.place, near.ok
}
