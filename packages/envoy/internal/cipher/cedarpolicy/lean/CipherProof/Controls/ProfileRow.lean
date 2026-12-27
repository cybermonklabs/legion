/-
What the translation says `policyrev.ProfileRow` is (`policyrev.go:77-86`): the eight fields of the Go, in
its order, and `json.RawMessage` as `jsontext.Value`, which it is an alias of in Go 1.27.3. Without
`policyrev-imports.go.txt` the type is opaque, and no statement here can be written.
-/
module

public import Perennial.Code.github_com.sjawhar.envoy.«internal».cipher.policyrev

@[expose] public section

namespace CipherProof.Controls

open Perennial
open Perennial.github_com.sjawhar.envoy.«internal».cipher.policyrev

/-- The Go type: each field's name and type, in order. -/
theorem profileRow_underlying [GooseExts] [GoGlobalContext] :
    ProfileRow.underlying = go.GoType.StructType
      [.FieldDecl go!"Name" go.string, .FieldDecl go!"Credential" go.string,
        .FieldDecl go!"GitHub" encoding.json.jsontext.Value.ty, .FieldDecl go!"Allow" encoding.json.jsontext.Value.ty,
        .FieldDecl go!"ProxyKind" go.string, .FieldDecl go!"PrivateKind" encoding.json.jsontext.Value.ty,
        .FieldDecl go!"Tier" go.string, .FieldDecl go!"BindingAppID" go.string] := by
  unfold ProfileRow.underlying ProfileRow.fields
  rfl

/-- The control: the type is not the one of seven fields that it was before `PrivateKind`. A statement about the
row that did not see that field would hold of both. -/
theorem profileRow_not_seven [GooseExts] [GoGlobalContext] :
    ProfileRow.underlying ≠ go.GoType.StructType
      [.FieldDecl go!"Name" go.string, .FieldDecl go!"Credential" go.string,
        .FieldDecl go!"GitHub" encoding.json.jsontext.Value.ty, .FieldDecl go!"Allow" encoding.json.jsontext.Value.ty,
        .FieldDecl go!"ProxyKind" go.string, .FieldDecl go!"Tier" go.string,
        .FieldDecl go!"BindingAppID" go.string] := by
  intro h
  unfold ProfileRow.underlying ProfileRow.fields at h
  injection h with h
  exact absurd (congrArg List.length h) (by simp)

/-- The Lean type of its values: a row is its eight fields and nothing else. -/
theorem profileRow_eta [GooseExts] (row : ProfileRow) :
    row = ⟨row.Name', row.Credential', row.GitHub', row.Allow', row.ProxyKind', row.PrivateKind', row.Tier',
      row.BindingAppID'⟩ :=
  rfl

end CipherProof.Controls
