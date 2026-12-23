package api

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// issueLabels is the issue key's labels as stored.
func issueLabels(t *testing.T, database *store.Store, key string) []string {
	t.Helper()
	var labels []string
	if err := database.Pool.QueryRow(context.Background(), `select labels from issues where key = $1`, key).Scan(&labels); err != nil {
		t.Fatalf("read the issue's labels: %v", err)
	}
	return labels
}

// TestLegionAndALookAlikeLabelAreTwoLabels: Dispatch keeps two labels as one only where
// strings.EqualFold matches them (labelKey). The Legion daemon (CarriesLegionLabel) reads the
// legion label by that rule.
//
// strings.ToLower maps LEGİON (with U+0130) to legion, but strings.EqualFold does not match the
// two labels: U+0130 is alone in its unicode.SimpleFold orbit. A de-duplication by
// strings.ToLower reads legion as a copy of LEGİON. Then labels_add of legion on an issue that
// carries LEGİON adds nothing, and neither Dispatch nor the daemon reads a Legion issue, so the
// daemon hands the issue over and Legion never runs it. The test:
//
//   - A person makes an issue labelled LEGİON and moves it to in_progress. The daemon's broker
//     token adds legion, as the daemon does when it hands an issue over. The issue then carries
//     both labels, and Dispatch's walk reads it as a Legion issue (legionManagedStatus).
//   - A person makes an issue with the labels Ä and ä. strings.EqualFold matches the two, so the
//     issue carries Ä alone.
//   - A person's PATCH writes the labels legion and LEGİON. The issue keeps both, in that order.
func TestLegionAndALookAlikeLabelAreTwoLabels(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	t.Run("the daemon adds legion to an issue that carries LEG\u0130ON", func(t *testing.T) {
		issue := rig.issue(t, []string{"LEG\u0130ON"}, "", "in_progress")
		added := rig.credential(t, legionDaemonToken).send(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
			"labels_add": []string{"legion"},
		})
		if added.Code != http.StatusOK {
			t.Fatalf("add legion to %s with the daemon's broker token: status=%d body=%s, want 200",
				issue, added.Code, added.Body.String())
		}
		labels := issueLabels(t, rig.database, issue)
		if want := []string{"LEG\u0130ON", "legion"}; !slices.Equal(labels, want) {
			t.Fatalf("%s after legion was added: labels %q, want %q", issue, labels, want)
		}
		tx, err := rig.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin the read of %s: %v", issue, err)
		}
		defer tx.Rollback(t.Context())
		if managed, err := legionManagedStatus(t.Context(), tx, issue); err != nil || !managed {
			t.Errorf("%s carries legion: legionManagedStatus = %t, %v, want a Legion issue", issue, managed, err)
		}
	})
	t.Run("\u00c4 and \u00e4 are one label", func(t *testing.T) {
		issue := rig.issue(t, []string{"\u00c4", "\u00e4"}, "", "")
		if got, want := issueLabels(t, rig.database, issue), []string{"\u00c4"}; !slices.Equal(got, want) {
			t.Errorf("%s made with the labels \u00c4 and \u00e4: labels %q, want %q", issue, got, want)
		}
	})
	t.Run("a person writes legion and LEG\u0130ON", func(t *testing.T) {
		issue := rig.issue(t, nil, "", "")
		written := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
			"labels": []string{"legion", "LEG\u0130ON"},
		})
		if written.Code != http.StatusOK {
			t.Fatalf("write the labels legion and LEG\u0130ON on %s as a person: status=%d body=%s, want 200",
				issue, written.Code, written.Body.String())
		}
		if got, want := issueLabels(t, rig.database, issue), []string{"legion", "LEG\u0130ON"}; !slices.Equal(got, want) {
			t.Errorf("%s after the person's write: labels %q, want %q", issue, got, want)
		}
	})
}

// TestEachLetterOfTheLegionLabelFoldsOnlyBetweenItsASCIICases holds the fact that the walk's
// comment rests on (legionManagedStatusSQL, issue_parent.go). The walk compares
// lower(label collate "C") with legion.Label, and the Legion daemon (CarriesLegionLabel) compares
// a label with it by strings.EqualFold. lower() in "C" changes only A-Z. strings.EqualFold
// matches a rune with each rune of its unicode.SimpleFold orbit. So the two agree only while each
// letter of legion.Label folds only between its own ASCII lower and upper case.
//
// A label with a k or an s breaks that. k folds with U+212A (the Kelvin sign), and s folds
// with U+017F (long s). lower() in "C" does not change either rune, so the walk would read no
// legion label where the daemon reads one.
func TestEachLetterOfTheLegionLabelFoldsOnlyBetweenItsASCIICases(t *testing.T) {
	t.Parallel()
	for _, letter := range legion.Label {
		if letter > unicode.MaxASCII || !unicode.IsLetter(letter) {
			t.Errorf("the legion label %q holds %q, which is not an ASCII letter", legion.Label, letter)
			continue
		}
		lower, upper := unicode.ToLower(letter), unicode.ToUpper(letter)
		for folded := unicode.SimpleFold(letter); folded != letter; folded = unicode.SimpleFold(folded) {
			if folded != lower && folded != upper {
				t.Errorf("%q of the legion label %q folds with %U (%q), which is neither %q nor %q: "+
					"lower() in the collation \"C\" does not change it, so the walk and strings.EqualFold disagree",
					letter, legion.Label, folded, folded, lower, upper)
			}
		}
	}
}
