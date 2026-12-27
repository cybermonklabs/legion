/-
What the translation says `policyrev.ProfileRow` is (`policyrev.go:77-85`): the seven fields of the Go, in
its order, and `json.RawMessage` as `jsontext.Value`, which it is an alias of in Go 1.27.3. Without
`policyrev-imports.go.txt` the type is opaque, and neither statement here can be written.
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
        .FieldDecl go!"ProxyKind" go.string, .FieldDecl go!"Tier" go.string,
        .FieldDecl go!"BindingAppID" go.string] := by
  unfold ProfileRow.underlying ProfileRow.fields
  rfl

/-- The Lean type of its values: a row is its seven fields and nothing else. -/
theorem profileRow_eta [GooseExts] (row : ProfileRow) :
    row = ⟨row.Name', row.Credential', row.GitHub', row.Allow', row.ProxyKind', row.Tier', row.BindingAppID'⟩ :=
  rfl

end CipherProof.Controls
