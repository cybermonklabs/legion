package core

import (
	"errors"

	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"

	"github.com/cybermonklabs/legion/dispatch/internal/refs"
)

func widerThanParentWords(err error) (words string, ok bool) {
	var wider *graphstore.VisibilityWiderThanParentError
	if !errors.As(err, &wider) {
		return "", false
	}
	return wider.Named(refs.StoreRef(wider.ChildKind, wider.ChildID), refs.StoreRef(wider.ParentKind, wider.ParentID)), true
}
