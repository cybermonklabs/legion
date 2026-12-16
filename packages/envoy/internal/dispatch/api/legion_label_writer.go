package api

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// takesLegionLabelOff says whether a write that leaves an issue with the labels after takes the
// legion label off an issue that carried it before. The label is matched in any case, as the
// Legion daemon reads it (strings.EqualFold, its CarriesLegionLabel).
func takesLegionLabelOff(before, after []string) bool {
	return carriesLegionLabel(before) && !carriesLegionLabel(after)
}

func carriesLegionLabel(labels []string) bool {
	return slices.ContainsFunc(labels, func(label string) bool { return strings.EqualFold(label, legion.Label) })
}

// refuseLegionLabelRemoval refuses writer's write that takes the legion label off the issue key of
// project unless writer is a person, Dispatch itself, or the project's registered controller on its
// own broker credential (controllerP0Role, the binding the p0 rule reads). Taking the label off
// stops Legion's work on the issue and on every issue below it, as a move to backlog does
// (INFRA-3570 design row 31), so an agent session may not do it to work, as it may not move work
// to backlog.
func refuseLegionLabelRemoval(ctx context.Context, q queryer, writer issueWriter, project, key string) error {
	if writer.actor.Kind != "session" {
		return nil
	}
	role, err := controllerP0Role(ctx, q, writer, project)
	if err != nil || role != "" {
		return err
	}
	return errorf(apicode.LegionLabelWriter, "only a person or the project's controller takes the legion label off %s: the label hands it to Legion, and taking it off stops it and every issue below it", key)
}
