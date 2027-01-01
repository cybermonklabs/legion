package core

import (
	"context"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cichecks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
)

const CiResultRole = "ci"

const CiResultIDPrefix = "ci-run:"

type CiRun struct {
	Id          int64     `json:"-" dispatch:"private"`
	Name        string    `json:"-" dispatch:"private"`
	Status      string    `json:"-" dispatch:"private"`
	Conclusion  string    `json:"-" dispatch:"private"`
	StartedAt   time.Time `json:"-" dispatch:"private"`
	CompletedAt time.Time `json:"-" dispatch:"private"`
	HtmlURL     string    `json:"-" dispatch:"private"`
	Title       string    `json:"-" dispatch:"private"`
	Summary     string    `json:"-" dispatch:"private"`
	App         CiApp     `json:"-" dispatch:"private"`
}

type CiApp struct {
	Id   int64  `json:"-" dispatch:"private"`
	Slug string `json:"-" dispatch:"private"`
}

func (d Deps) EventCIServing(ctx context.Context, q Queryer) (bool, error) {
	if !d.StagedCI {
		return true, nil
	}
	return cievents.Serving(ctx, q)
}

type CiHeadRead struct {
	Runs []cichecks.Run   `json:"-" dispatch:"private"`
	ByID map[int64]*CiRun `json:"-" dispatch:"private"`
	Err  error            `json:"-" dispatch:"private"`
}
