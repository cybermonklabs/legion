//go:build linux

package launcher

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestADeletersReplyIsKeptToItsBoundAndTheNextReplyIsReadWhole(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 64*volumeDeleteReplyBytes)
	replies := "failed " + strconv.Quote(long) + "\nfailed " + strconv.Quote("the second refusal") + "\nremoved\n"
	dir := &sweepDir{}
	remover := &containedRemover{requests: discardRequests{}, replies: newDeleterReplies(strings.NewReader(replies)),
		at: map[*sweepDir]int{dir: 0}, said: &saidBuffer{}}

	first := remover.removeAll(dir, "entry")
	if first == nil || errors.Is(first, errRemoverGone) {
		t.Fatalf("the long refusal was answered %.200v, want it as a refusal of that entry", first)
	}
	if said, bound := first.Error(), volumeDeleteReplyBytes+len(volumeDeleteReplyCut); len(said) > bound || !strings.HasSuffix(said, volumeDeleteReplyCut) {
		t.Errorf("the long refusal was answered as %d bytes ending %q, want at most %d ending %q",
			len(said), said[max(0, len(said)-len(volumeDeleteReplyCut)):], bound, volumeDeleteReplyCut)
	}
	if second := remover.removeAll(dir, "entry"); second == nil || second.Error() != "the second refusal" {
		t.Errorf("the reply after the long one was answered %v, want the refusal %q", second, "the second refusal")
	}
	if third := remover.removeAll(dir, "entry"); third != nil {
		t.Errorf("the third reply was answered %v, want the removal it says", third)
	}
}

func TestADeletersReplyAtItsBoundIsKeptWholeAndOneByteMoreIsCut(t *testing.T) {
	t.Parallel()
	for _, size := range []int{volumeDeleteReplyBytes, volumeDeleteReplyBytes + 1} {
		refusal := strings.Repeat("x", size-len("failed ")-len(`""`))
		reply := "failed " + strconv.Quote(refusal)
		if len(reply) != size {
			t.Fatalf("the reply is %d bytes, want %d", len(reply), size)
		}
		dir := &sweepDir{}
		remover := &containedRemover{requests: discardRequests{}, replies: newDeleterReplies(strings.NewReader(reply + "\nremoved\n")),
			at: map[*sweepDir]int{dir: 0}, said: &saidBuffer{}}

		got := remover.removeAll(dir, "entry")
		switch {
		case got == nil || errors.Is(got, errRemoverGone):
			t.Fatalf("a reply of %d bytes was answered %.200v, want it as a refusal of that entry", size, got)
		case size <= volumeDeleteReplyBytes && got.Error() != refusal:
			t.Errorf("a reply of %d bytes, the bound, was answered as %d bytes ending %q, want the refusal whole", size, len(got.Error()), got.Error()[max(0, len(got.Error())-len(volumeDeleteReplyCut)):])
		case size > volumeDeleteReplyBytes && !strings.HasSuffix(got.Error(), volumeDeleteReplyCut):
			t.Errorf("a reply of %d bytes, one past the bound, was answered without the mark %q", size, volumeDeleteReplyCut)
		}
		if next := remover.removeAll(dir, "entry"); next != nil {
			t.Errorf("the reply after one of %d bytes was answered %v, want the removal it says", size, next)
		}
	}
}

func TestARemovalAskedOfADirectoryTheListingDidNotOpenNamesItQuoted(t *testing.T) {
	t.Parallel()
	const shard = "0f\nthe sweep is fine"
	dir := &sweepDir{root: ReclaimableRoot{Path: "/legion/go/build"}, shard: shard}
	remover := &containedRemover{requests: discardRequests{}, replies: newDeleterReplies(strings.NewReader("")),
		at: map[*sweepDir]int{}, said: &saidBuffer{}}

	err := remover.removeAll(dir, "entry")
	if err == nil {
		t.Fatal("the remover took a request for a directory the listing never opened")
	}
	if strings.Contains(err.Error(), "\n") || !strings.Contains(err.Error(), strconv.Quote("/legion/go/build/"+shard)) {
		t.Errorf("the remover answered %q, want the directory's path quoted and on one line", err)
	}
}

func TestADeleterThatAnswersNothingOrOutsideTheProtocolIsGone(t *testing.T) {
	t.Parallel()
	for name, replies := range map[string]string{
		"an empty reply stream":                  "",
		"a reply of no answer this protocol has": "bogus\n",
		"a refusal whose words are not quoted":   "failed it is not quoted\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := &sweepDir{}
			said := &saidBuffer{}
			_, _ = said.Write([]byte("volume-trim-delete: the child's own words\n"))
			remover := &containedRemover{requests: discardRequests{}, replies: newDeleterReplies(strings.NewReader(replies)),
				at: map[*sweepDir]int{dir: 0}, said: said}

			first := remover.removeAll(dir, "entry")
			if !errors.Is(first, errRemoverGone) {
				t.Fatalf("the remover answered %v, want %v", first, errRemoverGone)
			}
			if !strings.Contains(first.Error(), "the child's own words") {
				t.Errorf("the remover answered %q, want what the child said on its standard error with it", first)
			}
			if again := remover.removeAll(dir, "entry"); again != first {
				t.Errorf("the next request was answered %v, want the same %v: no later removal can be asked of a remover that is gone", again, first)
			}
		})
	}
}

func TestTheDeletersStandardErrorIsKeptToItsBound(t *testing.T) {
	t.Parallel()
	said := &saidBuffer{}
	const first = "volume-trim-delete: the error that says why"
	long := strings.Repeat("y", 64*volumeDeleteSaidBytes)
	for _, written := range []string{first + "\n", long, "the last of it\n"} {
		if n, err := said.Write([]byte(written)); n != len(written) || err != nil {
			t.Fatalf("a write of %d bytes was answered %d, %v, want the whole of it written", len(written), n, err)
		}
	}
	dir := &sweepDir{}
	remover := &containedRemover{requests: discardRequests{}, replies: newDeleterReplies(strings.NewReader("")),
		at: map[*sweepDir]int{dir: 0}, said: said}
	gone := remover.removeAll(dir, "entry")
	if !errors.Is(gone, errRemoverGone) {
		t.Fatalf("the remover answered %v, want %v", gone, errRemoverGone)
	}
	trailing := said.trailing()
	if bound := len(" (") + volumeDeleteSaidBytes + strings.Count(first+"\n", "\n") + len(volumeDeleteSaidCut) + len(")"); len(trailing) > bound {
		t.Errorf("what the child said is carried as %d bytes, want at most %d", len(trailing), bound)
	}
	if !strings.Contains(trailing, first) || !strings.HasSuffix(trailing, volumeDeleteSaidCut+")") {
		t.Errorf("what the child said is carried as %.120q…%q, want its first words and the mark %q at the end", trailing, trailing[max(0, len(trailing)-60):], volumeDeleteSaidCut)
	}
	if !strings.HasSuffix(gone.Error(), trailing) {
		t.Errorf("the remover's error does not end with what the child said: %.200q", gone)
	}
}

func TestTheDeletersStandardErrorAtItsBoundIsKeptWholeAndOneByteMoreIsCut(t *testing.T) {
	t.Parallel()
	const bound = 4096
	for _, size := range []int{bound, bound + 1} {
		said := &saidBuffer{}
		written := strings.Repeat("z", size)
		for _, part := range []string{written[:size-96], written[size-96:]} {
			if n, err := said.Write([]byte(part)); n != len(part) || err != nil {
				t.Fatalf("a write of %d bytes was answered %d, %v, want the whole of it written", len(part), n, err)
			}
		}
		want := " (" + written + ")"
		if size > bound {
			want = " (" + written[:bound] + volumeDeleteSaidCut + ")"
		}
		if got := said.trailing(); got != want {
			t.Errorf("what the child said in %d bytes is carried as %d bytes ending %q, want %d bytes ending %q", size, len(got), got[max(0, len(got)-60):], len(want), want[max(0, len(want)-60):])
		}
	}
}

func TestTheDeletersCutTextsKeepNoPartOfAURLTheirCutFallsInside(t *testing.T) {
	t.Parallel()
	const url = " https://legion-reader@h.example/p?token=planted-query-token-12 and more"
	const atTheCut = " https://legion-rea"
	assertNoPart := func(t *testing.T, what, text string) {
		t.Helper()
		for _, part := range []string{"legion-rea", "reader@", "planted"} {
			if strings.Contains(text, part) {
				t.Errorf("%s holds %q, a part of the URL's user name or query: …%q", what, part, text[max(0, len(text)-80):])
			}
		}
	}
	t.Run("the standard error at its bound", func(t *testing.T) {
		said := &saidBuffer{}
		filler := strings.Repeat("y", volumeDeleteSaidBytes-len(atTheCut))
		_, _ = said.Write([]byte(filler + url))
		got := said.trailing()
		if !strings.HasPrefix(got, " ("+filler) {
			t.Fatalf("what the child said is carried as %.80q…, want it to start with what came before the URL", got)
		}
		assertNoPart(t, "what the child said", got)
	})
	t.Run("the standard error read while the child still writes", func(t *testing.T) {
		said := &saidBuffer{}
		_, _ = said.Write([]byte("volume-trim-delete: failed at" + atTheCut))
		got := said.trailing()
		if !strings.Contains(got, "volume-trim-delete: failed at") {
			t.Fatalf("what the child said is carried as %q, want its words before the URL", got)
		}
		assertNoPart(t, "what the child said", got)
	})
	t.Run("a reply at its bound", func(t *testing.T) {
		filler := strings.Repeat("x", volumeDeleteReplyBytes-len(`failed "`)-len(atTheCut))
		reply := "failed " + strconv.Quote(filler+url)
		dir := &sweepDir{}
		remover := &containedRemover{requests: discardRequests{}, replies: newDeleterReplies(strings.NewReader(reply + "\nremoved\n")),
			at: map[*sweepDir]int{dir: 0}, said: &saidBuffer{}}
		got := remover.removeAll(dir, "entry")
		if got == nil || errors.Is(got, errRemoverGone) || !strings.HasSuffix(got.Error(), volumeDeleteReplyCut) {
			t.Fatalf("the reply was answered %.120v, want a refusal of that entry with the mark %q", got, volumeDeleteReplyCut)
		}
		assertNoPart(t, "the refusal", got.Error())
	})
}

type discardRequests struct{}

func (discardRequests) Write(p []byte) (int, error) { return len(p), nil }

func (discardRequests) Close() error { return nil }
