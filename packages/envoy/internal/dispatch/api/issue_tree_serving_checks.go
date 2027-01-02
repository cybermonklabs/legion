package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func registerServingCheckTrees(reader *texttrees.Reader, checks []displaymodel.IssueTreeServingCheck) {
	for index := range checks {
		item := &checks[index]
		reader.TextIn(texttrees.ModeOfKind(graphstore.KindCheck), &item.TextTree, item.Text)
		for at := range item.Statements {
			statement := &item.Statements[at]
			reader.TextIn(texttrees.ModeOfKind(graphstore.KindRequirement), &statement.TextTree, statement.Text)
		}
	}
}
