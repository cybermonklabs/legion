package launcherconn

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// ProbeImage refuses on a link whose launcher did not say ProbesImage, or that was accepted without
// actor frames, and writes nothing there; on a link with both it sends launcher_probe_image and
// returns the launcher's answer of its ID.
func TestProbeImageOnlyOnALinkWhoseLauncherProbes(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
	defer cancel()
	request := shimwire.LauncherProbeImage{Args: []string{"--daemon-api-version", "7"}, BudgetMs: 1000}
	probing := shimwire.LauncherHello{Actor: true, Token: "actor-token", Sandbox: "actor-uid-1", PodUID: "actor-uid-1", LauncherID: "launcher-1", ProbesImage: true}

	for name, refused := range map[string]struct {
		hello       shimwire.LauncherHello
		actorFrames bool
	}{
		"a launcher that does not probe": {shimwire.LauncherHello{Actor: true, Token: "actor-token", Sandbox: "actor-uid-0", PodUID: "actor-uid-0", LauncherID: "launcher-0"}, true},
		"a link without actor frames":    {probing, false},
	} {
		link, end := serveLinkOf(t, NewLinks(), refused.hello, refused.actorFrames)
		if link.ProbesImage() {
			t.Errorf("%s: ProbesImage = true", name)
		}
		if _, err := link.ProbeImage(ctx, request); !errors.Is(err, ErrNoImageProbe) {
			t.Fatalf("%s: ProbeImage = %v, want ErrNoImageProbe", name, err)
		}
		end.quiet(300*time.Millisecond, name)
	}

	link, end := serveLinkOf(t, NewLinks(), probing, true)
	if !link.ProbesImage() {
		t.Fatal("ProbesImage = false on a link whose launcher probes")
	}
	type probed struct {
		result shimwire.LauncherProbeImageResult
		err    error
	}
	answered := make(chan probed, 1)
	go func() {
		result, err := link.ProbeImage(ctx, request)
		answered <- probed{result, err}
	}()
	sent, ok := end.next(10*time.Second, "the probe request").(shimwire.LauncherProbeImage)
	if !ok || sent.ID == "" || sent.BudgetMs != 1000 || len(sent.Args) != 2 {
		t.Fatalf("the daemon wrote %#v, want launcher_probe_image with an id and the request's arguments", sent)
	}
	end.write(shimwire.LauncherProbeImageResult{ID: "another", ExitCode: 9})
	end.write(shimwire.LauncherProbeImageResult{ID: sent.ID, ExitCode: 1, Ended: "exit status 1", Output: []byte("no\n")})
	got := <-answered
	if got.err != nil || got.result.ExitCode != 1 || string(got.result.Output) != "no\n" {
		t.Fatalf("ProbeImage = %+v, %v, want the launcher's answer of its id", got.result, got.err)
	}
}

// A probe's answer on a link whose launcher did not say ProbesImage ends the link, as any frame the
// link does not take does.
func TestAProbeAnswerOnALinkThatSentNoProbeEndsIt(t *testing.T) {
	t.Parallel()
	links := NewLinks()
	_, end := serveLink(t, links, "actor-uid-1", "actor-uid-1", true)
	end.write(shimwire.LauncherProbeImageResult{ID: "p1"})
	end.ended("a probe answer from a launcher that does not probe")
	if links.Link("actor-uid-1", "actor-uid-1") != nil {
		t.Fatal("Links still holds the ended link")
	}
}
