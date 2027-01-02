// Package inventoryhandlers handles the scratch-inventory module's operations (package
// inventoryops).
package inventoryhandlers

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/app/scratch/inventoryops"
	"github.com/cybermonklabs/legion/dispatch/internal/asof"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

// Each call's found is false where nothing stored has the key it names.
type Records interface {
	CountRemarks(ctx context.Context, project string, until *time.Time) (count int, found bool, err error)
	AddRemark(ctx context.Context, issue, body string, author model.Actor) (id string, found bool, err error)
	NameProject(ctx context.Context, project, name string) (found bool, err error)
}

type handlers struct{ records Records }

func Bindings(records Records, hooks routing.Hooks) []routing.Binding {
	handle := handlers{records}
	return []routing.Binding{
		routing.Bind(inventoryops.ReadRemarks, handle.readRemarks, hooks),
		routing.Bind(inventoryops.AddRemark, handle.addRemark, hooks),
		routing.Bind(inventoryops.NameProject, handle.nameProject, hooks),
	}
}

func (h handlers) readRemarks(ctx context.Context, in *inventoryops.ReadRemarksInput) (*inventoryops.ReadRemarksOutput, error) {
	project := in.Project
	var until *time.Time
	if cut, past := asof.CutFrom(ctx); past {
		at := cut.Time()
		until = &at
	}
	count, found, err := h.records.CountRemarks(ctx, project, until)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, apicode.Refuse(apicode.ProjectNotFound, "no project has the key %s", project)
	}
	return &inventoryops.ReadRemarksOutput{Body: inventoryops.RemarkCount{Project: project, Remarks: count}}, nil
}

func (h handlers) addRemark(ctx context.Context, in *inventoryops.AddRemarkInput) (*inventoryops.AddRemarkOutput, error) {
	person, err := in.Callers().Person()
	if err != nil {
		return nil, err
	}
	issue, body, author := in.Issue, in.Body.Body, person.(model.Actor)
	id, found, err := h.records.AddRemark(ctx, issue, body, author)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, apicode.Refuse(apicode.IssueNotFound, "no issue has the key %s", issue)
	}
	return &inventoryops.AddRemarkOutput{Body: inventoryops.Remark{ID: id, Issue: issue, Body: body, By: author.ID}}, nil
}

func (h handlers) nameProject(ctx context.Context, in *inventoryops.NameProjectInput) (*inventoryops.NameProjectOutput, error) {
	project, name := in.Project, in.Body.Name
	found, err := h.records.NameProject(ctx, project, name)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, apicode.Refuse(apicode.ProjectNotFound, "no project has the key %s", project)
	}
	return &inventoryops.NameProjectOutput{Body: inventoryops.ScratchName{Project: project, Name: name}}, nil
}
