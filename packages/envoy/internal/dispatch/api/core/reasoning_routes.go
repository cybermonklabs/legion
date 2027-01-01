package core

import (
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func widerThanParentWords(err error) (words string, ok bool) {
	var wider *graphstore.VisibilityWiderThanParentError
	if !errors.As(err, &wider) {
		return "", false
	}
	return wider.Named(refs.StoreRef(wider.ChildKind, wider.ChildID), refs.StoreRef(wider.ParentKind, wider.ParentID)), true
}
