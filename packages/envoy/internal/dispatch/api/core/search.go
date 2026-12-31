package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type SearchProjectShown struct {
	Viewer model.Viewer `json:"-" dispatch:"private"`
}

func (*SearchProjectShown) Error() string {
	return "api: a project the search names became readable while the search ran"
}
