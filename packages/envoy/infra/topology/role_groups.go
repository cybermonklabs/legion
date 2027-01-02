package topology

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	firstGroupsEnvVar = "ENVOY_COPIED_BUCKET_REPAIR"
	firstGroupsWord   = "first:"
	firstGroups       = firstGroupsWord + topology.RoleGroupsBucket

	roleGroupsStream = "KV_" + topology.RoleGroupsBucket
	roleGroupsCopy   = "KV_" + topology.RoleGroupsCopyBucket
	roleStoresGuide  = "packages/envoy/infra/docs/nats-hub.md#the-stores-of-the-role-service"

	selectBothGroups = "--stores takes " + roleGroupsStream + " and " + roleGroupsCopy + " only together"
	groupsLeftUnmade = "streams " + roleGroupsStream + " and " + roleGroupsCopy + " are missing and left unmade, and with them each store of the role service that this run has: " +
		"where this hub gets its first role service, set " + firstGroupsEnvVar + "=" + firstGroups + "; where it had one, they are lost (" + roleStoresGuide + ")\n"
	lostGroups = "another store of the role service stands, so the hub has lost this one and its records, and no run makes it again (" + roleStoresGuide + ")"
)

// readFirstGroups reports whether a person says that the hub gets the two stores of the role groups for the first
// time. Other words can stand before firstGroups: no run reads them yet.
func readFirstGroups(value string) (bool, error) {
	before, bucket, found := strings.Cut(value, firstGroupsWord)
	if !found {
		return false, nil
	}
	if bucket != topology.RoleGroupsBucket || before != "" && !strings.HasSuffix(before, ",") {
		return false, fmt.Errorf("%s is %q, and the one word with %s that it takes is %s, as the last one behind a comma or alone", firstGroupsEnvVar, value, firstGroupsWord, firstGroups)
	}
	return true, nil
}

// splitRoleStores divides rows into the two stores of the role groups, the other stores of the role service, and the
// rest.
func splitRoleStores(rows []topology.Store) (groups, beside, rest []topology.Store) {
	for _, row := range rows {
		switch {
		case row.Name() == roleGroupsStream, row.Name() == roleGroupsCopy:
			groups = append(groups, row)
		case slices.Contains(natsgrant.RoleServiceStores(), row.Name()):
			beside = append(beside, row)
		default:
			rest = append(rest, row)
		}
	}
	return groups, beside, rest
}

// storesBesideGroups are the other stores of the role service that belong on the servers of set, also those that
// --stores does not select.
func storesBesideGroups(set string) ([]topology.Store, error) {
	own, _, err := divideRows(set, topology.Declared())
	_, beside, _ := splitRoleStores(own)
	return beside, err
}

type groupsState int

const (
	groupsStand groupsState = iota
	// groupsNone says that the hub holds no store of the role service that the run's set has.
	groupsNone
	// groupsLost says that both are missing beside another store. A run over all nine makes these two first, so there
	// they have stood.
	groupsLost
)

func readGroups(ctx context.Context, conn reconcile.Requester, groups, beside []topology.Store) (groupsState, error) {
	for _, found := range []struct {
		rows  []topology.Store
		state groupsState
	}{{groups, groupsStand}, {beside, groupsLost}} {
		for _, row := range found.rows {
			if stands, err := reconcile.Stands(ctx, conn, row); stands || err != nil {
				return found.state, err
			}
		}
	}
	return groupsNone, nil
}

// applyRoleStores applies the rows of the role service. On a hub that holds none of them it makes them only where
// firstGroups says so, and then writes the first record of each role group, which gives its roles to the listener.
// Only a person knows that it is the first time: on servers that hold no other store of the service, both can also be
// lost after a group has moved to it, and a new record that names the listener would give its roles a second holder.
// Where one of the two is left, its records count, and the role service copies them into the other.
//
// The other stores wait until the records are written, and also while the two are left unmade: where one of them stands
// without the two, every later run takes the two for lost.
func (g *grantWait) applyRoleStores(groups, others []topology.Store) ([]reconcile.Change, error) {
	if len(groups) == 0 {
		return reconcile.Apply(g.held.work, g.held, others)
	}
	state, err := readGroups(g.held.work, g.held, groups, g.besideGroups)
	if err != nil {
		return nil, err
	}
	g.groupsLeft = state == groupsNone && !g.firstGroups
	if g.groupsLeft {
		return nil, nil
	}
	var changes []reconcile.Change
	switch state {
	case groupsNone:
		if changes, err = g.writeFirstGroups(groups); err != nil {
			return changes, err
		}
	case groupsStand:
		metadata, _, err := reconcile.Metadata(g.held.work, g.held, roleGroupsStream)
		if err != nil {
			return nil, err
		}
		if metadata[topology.RoleGroupKeysMetadataKey] == topology.RoleGroupKeysUnwritten {
			if changes, err = g.writeFirstGroups(groups); err != nil {
				return changes, err
			}
			break
		}
		others = append(slices.Clone(groups), others...)
	case groupsLost:
		for _, row := range groups {
			err = errors.Join(err, &reconcile.Refusal{Difference: reconcile.Difference{Stream: row.Name()}, Reason: lostGroups})
		}
	}
	made, othersErr := reconcile.Apply(g.held.work, g.held, others)
	return append(changes, made...), errors.Join(err, othersErr)
}

// writeFirstGroups makes the stores of the role groups that are missing and writes the first record of each group.
//
// A listener takes a store without records for a lost one. So the run makes topology.RoleGroupsBucket with
// topology.RoleGroupKeysMetadataKey, and takes that out once the records are written. A run that breaks off leaves it,
// and the next one goes on from there.
func (g *grantWait) writeFirstGroups(groups []topology.Store) ([]reconcile.Change, error) {
	marked := slices.Clone(groups)
	at := slices.IndexFunc(groups, func(row topology.Store) bool { return row.Name() == roleGroupsStream })
	config := *groups[at].Stream
	config.Metadata = map[string]string{topology.RoleGroupKeysMetadataKey: topology.RoleGroupKeysUnwritten}
	marked[at].Stream = &config
	changes, err := reconcile.Apply(g.held.work, g.held, marked)
	if err != nil {
		return changes, err
	}
	for _, key := range []string{bus.RoleGroupSmall, bus.RoleGroupRest} {
		written, err := rolestore.CreateGroup(g.held.work, g.held.conn, key, roles.Group{Side: roles.GroupListener})
		if err = errors.Join(err, written.CopyError); err != nil && !errors.Is(err, rolestore.ErrGroupExists) {
			return changes, fmt.Errorf("write the first record of %s: %w", key, err)
		}
	}
	written, err := reconcile.Apply(g.held.work, g.held, groups)
	return append(changes, written...), err
}

func nameLeftGroups(left bool, program string, stdout, stderr io.Writer) {
	if !left {
		return
	}
	_, err := io.WriteString(stdout, groupsLeftUnmade)
	printOutputError(stderr, program, "the stores that it left unmade", err)
}
