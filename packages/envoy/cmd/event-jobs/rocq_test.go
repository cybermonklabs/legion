package main

import (
	"fmt"
	"slices"
	"testing"
)

func TestRocqRecordsDeclarationsAndCountsProofTactics(t *testing.T) {
	t.Parallel()
	source := readRocq([]byte(`Require Import Coq.Init.Logic.
Module A.
Section S.
(* "*)" (* Admitted. *) admit. *)
Local Theorem first : True.
Proof. try admit. Admitted.
Definition text := "admit and ""Admitted.""".
Definition asName := A.admit.
Lemma second : True.
Proof. exact admit. Qed.
Module B.
Goal True.
Proof. first [ admit | exact I ]. Admitted.
End B.
Example demo : True. Proof. exact I. Qed.
End S.
End A.
Module Alias := A.
Remark last : True. Proof. exact I. Defined.
`))
	var got []string
	for _, d := range source.declarations {
		got = append(got, fmt.Sprintf("%s %s %d", d.Kind, describeDeclarationName(d.Name), d.Count))
	}
	want := []string{"Theorem A.first 2", "Definition A.text 0", "Definition A.asName 0", "Lemma A.second 1",
		"Goal <unnamed> 2", "Example A.demo 0", "Remark last 0"}
	if !source.certain || source.count != 5 || !slices.Equal(got, want) {
		t.Errorf("Rocq declarations = %v, count = %d, certain = %t; want %v, count 5 and certainty", got, source.count, source.certain, want)
	}
}

func TestRocqProofBoundaries(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, text   string
		count        uint32
		declarations []string
	}{
		{"brace then Admitted", "Lemma x : True. Proof. { exact I. } Admitted.", 1, []string{"Lemma x 1"}},
		{"selector and braces", "Lemma x : True /\\ True. Proof. split. 1: { admit. } 1: { exact I. } Admitted.", 2, []string{"Lemma x 2"}},
		{"bullet and nested braces", "Lemma x : True /\\ True. Proof. split. - { { exact I. } } - admit. Admitted.", 2, []string{"Lemma x 2"}},
		{"brace then Qed", "Lemma x : True. Proof. { exact I. } Qed. Lemma y : True. Admitted.", 1, []string{"Lemma x 0", "Lemma y 1"}},
		{"Abort", "Lemma x : False. Proof. Abort. Lemma y : True. Admitted.", 1, []string{"Lemma y 1"}},
		{"admit before Abort", "Lemma x : False. Proof. { admit. } Abort.", 1, nil},
		{"let in statement", "Lemma x : let y := 0 in y = 0. Proof. admit. Admitted.", 2, []string{"Lemma x 2"}},
		{"record in statement", "Lemma x : {| a := 0 |} = {| a := 0 |}. admit. Admitted.", 2, []string{"Lemma x 2"}},
		{"let in Definition statement", "Definition x : let y := 0 in y = 0. admit. Admitted.", 2, []string{"Definition x 2"}},
		{"inline Definition", "Definition x := let y := 0 in y.", 0, []string{"Definition x 0"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			source := readRocq([]byte(row.text))
			var got []string
			for _, d := range source.declarations {
				got = append(got, fmt.Sprintf("%s %s %d", d.Kind, describeDeclarationName(d.Name), d.Count))
			}
			if !source.certain || source.count != row.count || !slices.Equal(got, row.declarations) {
				t.Errorf("declarations = %v, count = %d, certain = %t; want %v, count %d and certainty", got, source.count, source.certain, row.declarations, row.count)
			}
		})
	}
}

func TestRocqCountsAdmitInEveryTacticPosition(t *testing.T) {
	t.Parallel()
	for _, tactic := range []string{
		"Timeout 5 admit",
		"[> admit | exact I ]",
		"[> exact I | admit ]",
		"match goal with | |- _ => admit end",
		"let k := admit in k",
	} {
		t.Run(tactic, func(t *testing.T) {
			source := readRocq([]byte("Lemma p : True. Proof. " + tactic + ". Admitted."))
			if !source.certain || source.count != 2 || len(source.declarations) != 1 || source.declarations[0].Count != 2 {
				t.Fatalf("want two placeholders in p, got %+v", source)
			}
		})
	}
}

func TestRocqCountsAdmitOutsideADeclaration(t *testing.T) {
	t.Parallel()
	source := readRocq([]byte(`Check (ltac:(admit) : True). Check A.admit. Check admitted. Check "admit". (* admit. *)`))
	if !source.certain || source.count != 1 || len(source.declarations) != 0 {
		t.Fatalf("want one placeholder outside all declarations, got %+v", source)
	}
}

func TestRocqReadsEveryNameInADeclarationCommand(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		text string
		want []string
	}{
		{"Lemma first : True with second : True. Proof. all: exact I. Qed.", []string{"Lemma first 0", "Lemma second 0"}},
		{"Module M. Axioms P Q : Prop. End M.", []string{"Axioms M.P 0", "Axioms M.Q 0"}},
		{"Parameters (a b : nat) (c : bool).", []string{"Parameters a 0", "Parameters b 0", "Parameters c 0"}},
		{"Lemma first : let n := 0 in match n with | _ => True end. Proof. exact I. Qed.", []string{"Lemma first 0"}},
		{"Definition picked := fix f (n : nat) : nat := g n with g (n : nat) : nat := n for f.", []string{"Definition picked 0"}},
		{"Lemma first : True with second : True. Proof. Abort.", nil},
	} {
		t.Run(row.text, func(t *testing.T) {
			source := readRocq([]byte(row.text))
			var got []string
			for _, d := range source.declarations {
				got = append(got, fmt.Sprintf("%s %s %d", d.Kind, describeDeclarationName(d.Name), d.Count))
			}
			if !source.certain || !slices.Equal(got, row.want) {
				t.Fatalf("want certain declarations %v, got %v (certain: %t)", row.want, got, source.certain)
			}
		})
	}
}

func TestRocqRefusesUnattributedMutualProofPlaceholders(t *testing.T) {
	t.Parallel()
	source := readRocq([]byte("Lemma first : True with second : True. Proof. all: admit. Admitted."))
	if source.certain {
		t.Fatalf("a mutual proof with placeholders has uncertain attribution, got %+v", source)
	}
}

func TestRocqRefusesNamelessAssertions(t *testing.T) {
	t.Parallel()
	source := readRocq([]byte("Lemma : True. Admitted."))
	if source.certain || len(source.declarations) != 0 {
		t.Fatalf("want uncertain evidence without a nameless Lemma, got %+v", source)
	}
}

func TestRocqRefusesAnUnfinishedProofBoundary(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"Lemma x : True. Proof. admit.", "Lemma x : True. exact I.", "Lemma x : True. Proof. } Qed."} {
		t.Run(text, func(t *testing.T) {
			if source := readRocq([]byte(text)); source.certain {
				t.Errorf("unfinished proof boundary left the count certain: %+v", source)
			}
		})
	}
}

func TestRocqRejectsLocalDefinitionsThatRewriteAdmit(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		`Ltac admit := exact I.`,
		`Local Tactic Notation "admit" := exact I.`,
		`Notation "admit" := I.`,
		`Ltac2 Notation "admit" := ().`,
	} {
		t.Run(text, func(t *testing.T) {
			if source := readRocq([]byte(text + "\nLemma x : True. Proof. admit. Admitted.")); source.certain {
				t.Fatal("a local definition of admit left the count certain")
			}
		})
	}
	for _, text := range []string{`(* Ltac admit := exact I. *)`, `Definition text := "Notation ""admit"" := I.".`} {
		t.Run(text, func(t *testing.T) {
			if source := readRocq([]byte(text + "\nLemma x : True. Proof. admit. Admitted.")); !source.certain || source.count != 2 {
				t.Errorf("count = %d, certain = %t; want two certain placeholders", source.count, source.certain)
			}
		})
	}
}
