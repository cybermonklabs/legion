package api

import (
	"context"
	"errors"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const taskTakePath = "/legion/v1/tasks/take"

const AnswerTaskTake AnswerID = "task-take"

var ErrTaskTakeRefused = errors.New("the task cannot be taken")

type TaskTakeResponse struct {
	Issue   string `json:"issue"`
	Task    string `json:"task"`
	Attempt string `json:"attempt"`
}

type TaskTaker func(ctx context.Context, architect supervise.Claim, issue, task string, current func() error) (TaskTakeResponse, error)
