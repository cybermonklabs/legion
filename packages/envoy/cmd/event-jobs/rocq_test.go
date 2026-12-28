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
	want := []string{"Theorem A.first 2", "Definition A.text 0", "Definition A.asName 0", "Lemma A.second 0",
		"Goal <unnamed> 2", "Example A.demo 0", "Remark last 0"}
	if !source.certain || source.count != 4 || !slices.Equal(got, want) {
		t.Errorf("Rocq declarations = %v, count = %d, certain = %t; want %v, count 4 and certainty", got, source.count, source.certain, want)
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
