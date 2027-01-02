package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestTheLaunchHolderForwardsEachHookItIsBoundTo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	taken := runtime.TakenPod{Operation: "launch-1", Issue: podUpdateIssue, PodUID: podUpdatePod, Act: runtime.PodAct(podUpdatePod)}
	holder := &launchRounds{}
	if ends, err := holder.ends(ctx, "token", podUpdatePod, roundTestRepository); ends || err != nil {
		t.Fatalf("an unbound holder's ends = %t, %v; want the pod kept", ends, err)
	}
	if err := holder.lastWord(ctx, "token", podUpdatePod); err != nil {
		t.Fatalf("an unbound holder's last word = %v, want nothing refused", err)
	}
	if err := holder.takes(ctx, taken); err != nil {
		t.Fatalf("an unbound holder's takes = %v, want nothing refused", err)
	}
	holder.took(ctx, taken)

	var asked, checked, recorded, told int
	refused := errors.New("the store refuses the record")
	holder.bind(func(context.Context, claim.Token, string, ghrepo.Repository) (bool, error) { asked++; return true, nil },
		func(context.Context, claim.Token, string) error { checked++; return refused },
		func(context.Context, runtime.TakenPod) error { recorded++; return refused },
		func(context.Context, runtime.TakenPod) { told++ })
	if ends, err := holder.ends(ctx, "token", podUpdatePod, roundTestRepository); !ends || err != nil || asked != 1 {
		t.Fatalf("the bound holder's ends = %t, %v after %d readings; want the bound reading's answer, once", ends, err, asked)
	}
	if err := holder.lastWord(ctx, "token", podUpdatePod); !errors.Is(err, refused) || checked != 1 {
		t.Fatalf("the bound holder's last word = %v after %d readings; want the bound check's refusal, once", err, checked)
	}
	if err := holder.takes(ctx, taken); !errors.Is(err, refused) || recorded != 1 {
		t.Fatalf("the bound holder's takes = %v after %d records; want the bound record's error, once", err, recorded)
	}
	if holder.took(ctx, taken); told != 1 {
		t.Fatalf("the bound holder told %d times, want once", told)
	}
}
