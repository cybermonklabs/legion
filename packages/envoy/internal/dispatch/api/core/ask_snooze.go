package core

import (
	"context"
)

type UserAskSnooze struct {
	SnoozedUntil string `json:"snoozed_until"`
}

const AskProjectRead = `
	select coalesce(i.project_key, ar.project_key)
	from asks a
	left join issues i on i.key = a.issue_key
	left join artifacts ar on ar.id = a.artifact_id
	where a.id = $1`

func ReadAskProject(ctx context.Context, q Queryer, id string) (string, error) {
	var project *string
	if err := q.QueryRow(ctx, AskProjectRead, id).Scan(&project); err != nil {
		return "", err
	}
	if project == nil {
		return "", nil
	}
	return *project, nil
}
