package sandbox

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testdoc"
)

// What an operator makes of an issue pod that went away starts from what ended it, and
// docs/kubernetes.md's section on that, **What ended the pod.** in "The disk dies with its pod",
// is where they read it: the line the daemon writes for an end, the readings that line carries,
// which ends are read neither way, and what this release does with the reading. A section that
// does not name the line leaves the operator to search the logs for words they do not know, and
// one that says an end from outside the pod costs its roles nothing sends them looking for a
// continue this release does not make.
//
// This check does not read the guide. It reads eviction_doc_extract.txt, this package's own copy
// of the region in the guide's bytes, which internal/textcheck's
// TestTheKubernetesDocExtractsAreTheGuidesOwnLines holds to the guide's lines between the same
// markers. The split is what keeps docs/kubernetes.md out of this job's filter: a declared read
// applies to every compiled source file of a run, so a test that reads the guide starts the whole
// daemon Go lane on a documentation-only edit. The copy names the region by the two markers
// below, and internal/testdoc fails a check whose markers name no region of it, so a reworded
// section is its markers changed here, in the copy and in the guide in one commit.
//
// The check reads one region, bounded by its first and last words, and fails by naming the marker
// it could not find. That bound is the whole structure. The reclaim paragraph's own checks
// (reclaim_doc_test.go) were written after an earlier version of them passed over a paragraph that
// was wrong, because a word it searched for happened to appear elsewhere in a document of
// thousands of lines; a search of the whole guide for one of this section's phrases would pass
// here the same way, on a sentence of another section, whatever this one says.
//
// Where the region is a list, it is read as a list: the two readings of an end from outside the
// pod are two bullets, each held to the facts of its own bullet. A fact proved from the region's
// flat text alone would let the deletion-timestamp reading borrow the cluster's three reasons.
//
// The line, the two readings, the three cluster reasons and the reason that needs the condition
// come from the code they document (endReadingLine, runtime.PodEndNotOurs, runtime.PodEndOurs,
// clusterEndedReasons, evictedReason), never from a list written beside the check: a reason added
// to the set is then a reason the document must name, and nobody has to remember to edit this
// file.
//
// What this check cannot do: it reads what the document says, never whether it is true. A reader
// is still the only check on that.
const (
	// evictionDocExtract is read from this package's own directory, where the file sits beside
	// the code it is about and needs no declared read of its own.
	evictionDocExtract = "eviction_doc_extract.txt"

	endReadingsStart = "The daemon reads what ended each watched pod where"
	endReadingsEnd   = "ends with the words the reading was made from and the reason the cluster gave."
)

// The line one pod end writes and the readings it carries; the ends read neither way — the
// kubelet's eviction for a limit of the pod's own, the pod's own memory or ephemeral-storage use
// over its request under node pressure though it carries the condition, and a reason outside the
// cluster's three — with disk use in the pod's emptyDir volumes, which names no container; the
// cause read with a death of the pod's own use; and what this release's supervisor does with the
// reading and the cause, which is nothing: each end is counted as a stop of each role's process,
// as before, and the reading reaches a role only as words.
func TestKubernetesDocStatesWhatEndedAPodAndThatEachEndIsHandledAsBefore(t *testing.T) {
	t.Parallel()
	const what = `docs/kubernetes.md's "What ended the pod." section of "The disk dies with its pod"`
	lines, region := testdoc.Region(t, evictionDocExtract, what, endReadingsStart, endReadingsEnd)
	testdoc.RequireDocFacts(t, what, region, []testdoc.Fact{
		{Fact: "the line one pod end writes", Phrase: endReadingLine},
		{Fact: "that the line is at warning level for an end from outside the pod and at info level for the daemon's own",
			Phrase: "The line is at warning level for an end from outside the pod and at info level for the daemon's own end."},
		{Fact: "that an end read at a boot writes its line once the reconciliation has adopted the pod's claims, and only once",
			Phrase: "writes that line once the reconciliation has adopted them (`tellEndReadings`), and only once"},
		{Fact: "the reading of an end from outside the pod", Phrase: string(runtime.PodEndNotOurs)},
		{Fact: "the reading of an end the daemon itself started", Phrase: string(runtime.PodEndOurs)},
		{Fact: "that an end the daemon itself started stays its own", Phrase: "An end the daemon itself started reads"},
		{Fact: "that the kubelet's eviction with no condition is read neither way",
			Phrase: "`" + evictedReason + "` with no `DisruptionTarget` condition is such an end"},
		{Fact: "the three limits that eviction is for",
			Phrase: "its own ephemeral-storage limit, a container's ephemeral-storage limit or an `emptyDir`'s `sizeLimit`"},
		{Fact: "a reason outside the three, which is read neither way", Phrase: "UnexpectedAdmissionError"},
		{Fact: "that an eviction naming a container of the pod over its memory request is read neither way",
			Phrase: "An eviction for node memory pressure whose kubelet message names a container of the pod using more memory than it requested is such an end too"},
		{Fact: "the sentence of the kubelet's message that names such a container", Phrase: "has larger consumption of memory."},
		{Fact: "that a message naming no container of the pod is a neighbour's",
			Phrase: "names no container of the pod's own spec is a neighbour's"},
		{Fact: "that an eviction naming a container of the pod over its ephemeral-storage request is read neither way",
			Phrase: "An eviction for node disk pressure whose kubelet message names a container of the pod using more ephemeral storage than it requested is such an end too"},
		{Fact: "the sentence of the kubelet's message that names a container over its ephemeral-storage request",
			Phrase: "has larger consumption of ephemeral-storage."},
		{Fact: "that disk use in the pod's emptyDir volumes names no container", Phrase: "names no container in that message"},
		{Fact: "that a pod whose ephemeral-storage request equals its limit is evicted by that limit first",
			Phrase: "A pod whose ephemeral-storage request equals its limit is evicted by that limit first"},
		{Fact: "the memory limit read as the cause when a roles container ended OOMKilled",
			Phrase: "the memory limit of a `roles` container that ended `OOMKilled`"},
		{Fact: "that the cause is carried also when the pod has left the store before the claim is checked",
			Phrase: "a role's end carries it also when the pod has left the store before the claim is checked"},
		{Fact: "that this release's supervisor acts on neither the reading nor the cause",
			Phrase: "this release's supervisor acts on neither"},
		{Fact: "that each end is counted as a stop of each role's process, whatever its reading",
			Phrase: "counts the end as a stop of that role's process, whichever reading the end carries"},
		{Fact: "that the reading reaches a role only as words", Phrase: "The reading reaches a role only as words"},
	})

	bullets := testdoc.RegionBullets(lines)
	if len(bullets) != 2 {
		t.Fatalf("%s lists %d readings of an end from outside the pod, want 2: %q", what, len(bullets), bullets)
	}
	if deletion, ok := testdoc.BulletNaming(t, what, bullets, "deletion timestamp"); ok {
		testdoc.RequireDocFacts(t, what+", its deletion-timestamp bullet", deletion, []testdoc.Fact{
			{Fact: "that no act of the daemon's own accounts for the deletion", Phrase: "no act of the daemon's own accounts for"},
		})
	}
	cluster, ok := testdoc.BulletNaming(t, what, bullets, "DisruptionTarget")
	if !ok {
		return
	}
	// The reasons come from the code this bullet documents, so a reason added to the set is a
	// reason the document must name from that moment, with nobody reminded to edit either file.
	for _, reason := range clusterEndedReasons {
		if !strings.Contains(cluster, "`"+reason+"`") {
			t.Errorf("%s's bullet for what the cluster says ended a pod does not name the reason %q, which is one of the "+
				"reasons read as an end from outside the pod (clusterEndedReasons): an operator reading that reason in a "+
				"pod's status is left to guess how the daemon read it. The bullet is: %q", what, reason, cluster)
		}
	}
	testdoc.RequireDocFacts(t, what+", its DisruptionTarget bullet", cluster, []testdoc.Fact{
		{Fact: "that the kubelet's eviction reason is an end from outside the pod only with the condition",
			Phrase: "`" + evictedReason + "` is such an end only with the condition"},
		{Fact: "that the pod's own memory or ephemeral-storage use over its request is no end from outside the pod, though it carries the condition",
			Phrase: "using more memory, or more ephemeral storage, than it requested is not such an end, though it carries the condition"},
	})
}
