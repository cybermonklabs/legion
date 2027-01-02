package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type volumeSeam struct {
	reports chan volumeReport
	err     error
}

type volumeReport struct {
	issue  string
	podUID string
	report shimwire.LauncherVolumeReport
}

func newVolumeSeam() *volumeSeam { return &volumeSeam{reports: make(chan volumeReport, 8)} }

func (v *volumeSeam) reported(_ context.Context, issue, podUID string, report shimwire.LauncherVolumeReport) error {
	v.reports <- volumeReport{issue: issue, podUID: podUID, report: report}
	return v.err
}

func (v *volumeSeam) took(t *testing.T, what string) volumeReport {
	t.Helper()
	select {
	case report := <-v.reports:
		return report
	case <-time.After(5 * time.Second):
		t.Fatalf("the seam was given no report while the test waited for %s", what)
		return volumeReport{}
	}
}

func volumeLaunchers(seam runtime.VolumeReported) *launchers {
	return newLaunchers(testLeakCheck, nil, nil, nil, nil, seam, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestTheLauncherServesAVolumeReportAndHandsItToTheSeam(t *testing.T) {
	t.Parallel()
	seam := newVolumeSeam()
	launchers := volumeLaunchers(seam.reported)
	session := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod-uid", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	writer := shimwire.NewWriter(peer)

	measured := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	sweep := shimwire.LauncherVolumeReport{
		Trimmer: "trim-1", Episode: 1, RaisedBy: shimwire.VolumeEpisodeFirst,
		UsedBytes: 48 << 30, FreeBytes: 2 << 30, FreedBytes: 1 << 30,
		StopReason:   "nothing left older than the minimum age",
		RefusedReads: []string{"pid 42"},
		Sizes: []shimwire.LauncherVolumeSize{
			{Path: "caches/uv", Bytes: 12 << 30, BytesOverHour: 11 << 30, BytesOverDay: 9 << 30},
		},
		SizesAt: measured,
	}
	if err := writer.WriteFrame(sweep); err != nil {
		t.Fatalf("write the trimmer's report: %v", err)
	}

	got := seam.took(t, "the trimmer's first report")
	if got.issue != testTree || got.podUID != "pod-uid" {
		t.Fatalf("the seam was given issue %q pod %q, want %q and the pod the launcher authenticated for", got.issue, got.podUID, testTree)
	}
	if got.report.Trimmer != "trim-1" || got.report.Episode != 1 || got.report.UsedBytes != 48<<30 ||
		got.report.FreeBytes != 2<<30 || got.report.FreedBytes != 1<<30 ||
		got.report.StopReason != sweep.StopReason || len(got.report.RefusedReads) != 1 ||
		len(got.report.Sizes) != 1 || got.report.Sizes[0] != sweep.Sizes[0] || !got.report.SizesAt.Equal(measured) {
		t.Fatalf("the seam was given %+v, want the sweep the launcher reported", got.report)
	}

	if err := writer.WriteFrame(shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 7}}); err != nil {
		t.Fatalf("write the state frame after the report: %v", err)
	}
	if !testwait.Holds(5*time.Second, 5*time.Millisecond, func() bool {
		state, connected := launchers.State(workerToken, "pod-uid")
		return connected && state.Child != nil && state.Child.Generation == 7
	}) {
		state, connected := launchers.State(workerToken, "pod-uid")
		t.Fatalf("after the volume report the launcher is connected=%t state=%+v, want the connection still serving", connected, state)
	}
}

func TestEverySweepsVolumeReportReachesTheSeamInOrder(t *testing.T) {
	t.Parallel()
	seam := newVolumeSeam()
	launchers := volumeLaunchers(seam.reported)
	session := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod-uid", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	writer := shimwire.NewWriter(peer)

	for episode := 1; episode <= 3; episode++ {
		if err := writer.WriteFrame(shimwire.LauncherVolumeReport{Trimmer: "trim-1", Episode: episode,
			RaisedBy: shimwire.VolumeEpisodeFirst, UsedBytes: int64(episode) << 30}); err != nil {
			t.Fatalf("write sweep %d's report: %v", episode, err)
		}
	}
	for episode := 1; episode <= 3; episode++ {
		got := seam.took(t, "the report of sweep 3")
		if got.report.Episode != episode {
			t.Fatalf("the seam was given episode %d where sweep %d's report was next; the frame loop is what keeps them in order", got.report.Episode, episode)
		}
	}
}

func TestAVolumeReportTheDaemonCannotRecordLeavesTheConnection(t *testing.T) {
	t.Parallel()
	seam := newVolumeSeam()
	seam.err = context.DeadlineExceeded
	launchers := volumeLaunchers(seam.reported)
	session := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod-uid", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	writer := shimwire.NewWriter(peer)

	if err := writer.WriteFrame(shimwire.LauncherVolumeReport{Trimmer: "trim-1", Episode: 1, RaisedBy: shimwire.VolumeEpisodeFirst}); err != nil {
		t.Fatalf("write the report the daemon cannot record: %v", err)
	}
	seam.took(t, "the report the daemon cannot record")
	if err := writer.WriteFrame(shimwire.LauncherVolumeReport{Trimmer: "trim-1", Episode: 2, RaisedBy: shimwire.VolumeEpisodeRise}); err != nil {
		t.Fatalf("write the next sweep's report: %v", err)
	}
	if got := seam.took(t, "the next sweep's report"); got.report.Episode != 2 {
		t.Fatalf("the seam was given episode %d after a failed record, want the next sweep's own report", got.report.Episode)
	}
}

func TestALauncherWithNoVolumeSeamStillServesTheReport(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	session := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod-uid", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	writer := shimwire.NewWriter(peer)

	if err := writer.WriteFrame(shimwire.LauncherVolumeReport{Trimmer: "trim-1", Episode: 1, RaisedBy: shimwire.VolumeEpisodeFirst}); err != nil {
		t.Fatalf("write the report to a runtime with no seam: %v", err)
	}
	if err := writer.WriteFrame(shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 3}}); err != nil {
		t.Fatalf("write the state frame after the report: %v", err)
	}
	if !testwait.Holds(5*time.Second, 5*time.Millisecond, func() bool {
		state, connected := launchers.State(workerToken, "pod-uid")
		return connected && state.Child != nil && state.Child.Generation == 3
	}) {
		state, connected := launchers.State(workerToken, "pod-uid")
		t.Fatalf("the launcher with no volume seam is connected=%t state=%+v after a report, want the connection still serving", connected, state)
	}
}

func TestAVolumeReportTheFramesRuleRefusesIsDroppedAndLeavesTheConnection(t *testing.T) {
	t.Parallel()
	logs := &bytes.Buffer{}
	seam := newVolumeSeam()
	launchers := newLaunchers(testLeakCheck, nil, nil, nil, nil, seam.reported, nil, slog.New(slog.NewTextHandler(logs, nil)))
	session := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod-uid", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	writer := shimwire.NewWriter(peer)

	overCap := shimwire.LauncherVolumeReport{Trimmer: "trim-1", Episode: 1, RaisedBy: shimwire.VolumeEpisodeFirst, UsedBytes: 48 << 30}
	for at := range shimwire.VolumeReportRefusedReads + 1 {
		overCap.RefusedReads = append(overCap.RefusedReads, fmt.Sprintf("process %d: /proc/%d/fd: permission denied", at, at))
	}
	for _, refused := range []shimwire.LauncherVolumeReport{
		{Episode: 1, RaisedBy: shimwire.VolumeEpisodeFirst, UsedBytes: 48 << 30},
		{Trimmer: "trim-1", Episode: 0, RaisedBy: shimwire.VolumeEpisodeFirst, UsedBytes: 48 << 30},
		overCap,
	} {
		if err := writer.WriteFrame(refused); err != nil {
			t.Fatalf("write the report the frame's rule refuses: %v", err)
		}
	}
	if err := writer.WriteFrame(shimwire.LauncherVolumeReport{Trimmer: "trim-1", Episode: 2,
		RaisedBy: shimwire.VolumeEpisodeRise, UsedBytes: 49 << 30}); err != nil {
		t.Fatalf("write the report the daemon can count: %v", err)
	}

	got := seam.took(t, "the report the daemon can count")
	if got.report.Trimmer != "trim-1" || got.report.Episode != 2 {
		t.Fatalf("the seam was given trimmer %q episode %d, want the valid report alone: a report the frame's rule refuses must be dropped",
			got.report.Trimmer, got.report.Episode)
	}
	const refusedLine = "the pod's cache trimmer sent a report the daemon refuses, which is dropped; the connection stays open"
	if said := strings.Count(logs.String(), refusedLine); said != 3 {
		t.Errorf("the daemon logged %d lines saying %q, want one for each of the three reports it dropped: %s", said, refusedLine, logs.String())
	}
	for _, want := range []string{"carries no trimmer", "episode is 0",
		fmt.Sprintf("refusedReads holds %d entries, past the %d a report may hold", shimwire.VolumeReportRefusedReads+1, shimwire.VolumeReportRefusedReads)} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the daemon logged no line holding %q for the reports it dropped: %s", want, logs.String())
		}
	}

	if err := writer.WriteFrame(shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 9}}); err != nil {
		t.Fatalf("write the state frame after the dropped reports: %v", err)
	}
	if !testwait.Holds(5*time.Second, 5*time.Millisecond, func() bool {
		state, connected := launchers.State(workerToken, "pod-uid")
		return connected && state.Child != nil && state.Child.Generation == 9
	}) {
		state, connected := launchers.State(workerToken, "pod-uid")
		t.Fatalf("after a report the frame's rule refuses the launcher is connected=%t state=%+v, want the connection still serving", connected, state)
	}
}
