package resultkit

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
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

type CiHeadRead struct {
	Runs []cichecks.Run   `json:"-" dispatch:"private"`
	ByID map[int64]*CiRun `json:"-" dispatch:"private"`
	Err  error            `json:"-" dispatch:"private"`
}
