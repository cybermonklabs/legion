package goingkit

import (
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func WiderThanParentWords(err error) (words string, ok bool) {
	var wider *graphstore.VisibilityWiderThanParentError
	if !errors.As(err, &wider) {
		return "", false
	}
	return wider.Named(refs.StoreRef(wider.ChildKind, wider.ChildID), refs.StoreRef(wider.ParentKind, wider.ParentID)), true
}
