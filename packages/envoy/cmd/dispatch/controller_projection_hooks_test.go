//go:build testhooks

package main

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

func setProjectionHook(t *testing.T, hook *func(), run func()) {
	t.Helper()
	var once sync.Once
	t.Cleanup(setControllerProjectionHook(hook, func() { once.Do(run) }))
}

func TestInstallProjectionRetriesWhenARenewalLandsDuringTheCensus(t *testing.T) {
	const oldHolder, newHolder, worker = "ses_census_old", "ses_census_new", "projection-census"
	rig := startProjectionRig(t, oldHolder)
	rig.startWorker(t, worker, true)
	rig.writeHolder(t, newHolder)
	renewed := make(chan error, 1)
	setProjectionHook(t, &afterControllerCensusKeys, func() { renewed <- rig.putHolder(newHolder) })

	answer := rig.operate(t, installProjection(worker), projectionProject)
	require.NoError(t, testwait.Receive(t, "the renewal during the census", renewed))
	require.Equal(t, "the authoritative role bucket changed during the controller census", answer.Error)
	require.False(t, rig.state(t, newHolder).Controller, "a refused census must write nothing")

	answer = rig.operate(t, installProjection(worker), projectionProject)
	require.Empty(t, answer.Error, "asking again after the renewal installs")
	require.True(t, rig.state(t, newHolder).Controller)
}

func TestInstallProjectionRefusesWhenAHolderChangedAfterTheCensus(t *testing.T) {
	const oldHolder, newHolder, laterHolder, worker = "ses_stale_old", "ses_stale_new", "ses_stale_later", "projection-stale"
	rig := startProjectionRig(t, oldHolder)
	rig.startWorker(t, worker, true)
	rig.writeHolder(t, newHolder)
	changed := make(chan error, 1)
	setProjectionHook(t, &beforeControllerProjectionReplace, func() { changed <- rig.putHolder(laterHolder) })
	digest := rig.membershipDigest(t)

	answer := rig.operate(t, installProjection(worker), projectionProject)
	require.NoError(t, testwait.Receive(t, "the holder change after the census", changed))
	require.Equal(t, ErrControllerCensusStale.Error(), answer.Error)
	require.True(t, rig.state(t, oldHolder).Controller)
	require.False(t, rig.state(t, newHolder).Controller)
	require.False(t, rig.state(t, laterHolder).Controller)
	require.Equal(t, digest, rig.membershipDigest(t))
}

func TestInstallProjectionIgnoresARenewalAfterTheCensus(t *testing.T) {
	const oldHolder, newHolder, worker = "ses_renewal_old", "ses_renewal_new", "projection-renewal"
	rig := startProjectionRig(t, oldHolder)
	rig.startWorker(t, worker, true)
	rig.writeHolder(t, newHolder)
	renewed := make(chan error, 1)
	setProjectionHook(t, &beforeControllerProjectionReplace, func() { renewed <- rig.putHolder(newHolder) })

	answer := rig.operate(t, installProjection(worker), projectionProject)
	require.NoError(t, testwait.Receive(t, "the renewal after the census", renewed))
	require.Empty(t, answer.Error)
	require.True(t, rig.state(t, newHolder).Controller)
	require.False(t, rig.state(t, oldHolder).Controller)
}
