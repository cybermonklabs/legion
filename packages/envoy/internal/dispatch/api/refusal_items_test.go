package api

import (
	"context"
	"slices"
	"testing"
)

func TestARefusalNotesEachItemOnce(t *testing.T) {
	t.Parallel()
	first, second := refusalItem{Table: "artifacts", ID: "a"}, refusalItem{Table: "asks", ID: "a"}
	noteRefusalItem(t.Context(), first)

	noted := &refusalItems{}
	ctx := context.WithValue(t.Context(), refusalItemsKey{}, noted)
	for _, item := range []refusalItem{first, second, first} {
		noteRefusalItem(ctx, item)
	}
	if want := []refusalItem{first, second}; !slices.Equal(noted.items, want) {
		t.Errorf("the refusal notes %+v, want %+v", noted.items, want)
	}
}
