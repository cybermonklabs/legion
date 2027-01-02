import Airlock.Model

/-!
# Airlock proofs

The theorems requirement R8 asks for — `T1`, `T1_structure`, `T2` and `rewrite_some_iff_allow`
— with `T4`, that every kind of a valid rules file and every inline rule names a host, and
`no_widen`, that a request the decision carries for a name is one its kind's `allow` and its
binding's own `allow` both allow, so a profile never widens its kind. None of them puts a
condition on the incoming request: `check`'s own last refusal — a request that already carries
the real value — is what buys that, so a theorem about the rewrite needs no freshness
hypothesis. `check_ok`, `ite_ok_iff`, `swapHeader_fst`, `swapHeader_of_not_allowed` and
`filter_keepHeader` are the lemmas those are read through.

`covers_sound` is the promise of the policy load's cover rule: a profile whose rows `covers`
accepts against its kind's `allow` allows no request that its kind refuses, and
`outside_eq_none_iff` says `outside` answers nothing exactly then. `validate_iff` proves that
`validate`, the Boolean `T4` reads, is `validateError`'s answer of nothing, where
`validateError` is the copy of Go's `Validate` the comparison holds to the Go. `Axioms.lean`
prints the axioms of every theorem here, and check k15 prints their statements.

`no_widen` is proved from `check` and `admit` themselves and comes first, and `check_ok` reads
its two `allow` conjuncts from it, so a model that skips one of the two lists fails the build on
`no_widen`. Both read the refusals off whatever their number (`ok_of_refusals`), so a model that
drops a refusal fails on the theorem whose statement names it, not on a count.
-/

namespace Airlock

/-- The incoming headers without `Cipher-Repository`, in any case spelling: the headers the
rewrite answers. It is written out here, the header's name in the open, rather than read from
the model's `keepHeader`, so a model that kept the header, or removed another one, fails to
prove `T1_structure` rather than restating what it does. -/
def withoutCipherRepository (hs : List (String × String)) : List (String × String) :=
  hs.filter fun h => lowerAscii h.1 != "cipher-repository"

/-- One refusal of `check` read off: an `if` that refuses when its condition holds answers
`ok` exactly when the condition does not hold and the `else` branch answers it. -/
theorem ite_ok_iff {α : Type} {c : Prop} [Decidable c] {e : String} {x : Except String α}
    {v : α} : ((if c then .error e else x) = .ok v) ↔ (¬c ∧ x = .ok v) := by
  split <;> simp_all

/-- The last conjunct of a right-nested conjunction is the `ok` the refusals were read off
down to; `ok_of_refusals` walks to it whatever the number of refusals before it, so the proofs
below hold the conditions `check` reads, not how many of them there are. -/
macro "ok_of_refusals" h:ident : tactic =>
  `(tactic| repeat (first | exact $h | replace $h:ident := ($h).2))

/-- No widening: a request `check` carries for a name is one the name's kind's `allow` allows
and one its binding's own `allow` allows. A profile's `allow` narrows its one name and never
widens its kind, whatever rows it holds: a row its kind's `allow` does not hold allows
nothing. -/
theorem no_widen {rules : Rules} {g : Grant} {value : String} {r : Request} {b : Binding}
    {k : Kind} (h : check rules g value r = .ok (b, k)) :
    lookup rules g.secret = some b ∧ kindOf rules b = some k ∧
      allowOK k.allow r = true ∧ allowOK b.allow r = true := by
  unfold check at h
  split at h
  · cases h
  rename_i bk ha
  rw [ite_ok_iff] at h
  obtain ⟨-, hbk⟩ := h
  cases hbk
  unfold admit at ha
  rw [ite_ok_iff] at ha
  obtain ⟨-, ha⟩ := ha
  split at ha
  · cases ha
  rename_i b' hl
  split at ha
  · cases ha
  rename_i k' hk
  simp only [ite_ok_iff] at ha
  have hok : (Except.ok (b', k') : Except String (Binding × Kind)) = .ok (b, k) := by
    ok_of_refusals ha
  cases hok
  refine ⟨hl, hk, ?_, ?_⟩ <;> simp_all

/-- Everything `check` establishes when it accepts: the binding and the kind, that the kind
names a host and binds the CONNECT host, that the CONNECT port is 443, that the TLS name and
the Host header are that host, that the path holds no dot segment, that a request under either
`allow` list (`listed`) holds no empty segment, no dot segment with a `;` parameter and no
escaped `/`, `.`, `\` or `%` in its decoded path and, as the command sent it, no encoded slash and
no backslash, that the kind's `allow` and the binding's `allow` both allow the request (read from
`no_widen`), that a request under either `allow` list carries no method override header and no
method override parameter, and that no header of the incoming request carries the value. -/
theorem check_ok {rules : Rules} {g : Grant} {value : String} {r : Request} {b : Binding}
    {k : Kind} (h : check rules g value r = .ok (b, k)) :
    lookup rules g.secret = some b ∧ kindOf rules b = some k ∧ k.hostList ≠ [] ∧
      hostBound k.hostList r.connectHost = true ∧ r.connectPort = 443 ∧
      r.sni = r.connectHost ∧ r.hostHeader = r.connectHost ∧
      hasDotSegment r.path = false ∧ (listed k b && hasEmptySegment r.path) = false ∧
      (listed k b && hasEncodedSlash r.rawPath) = false ∧
      (listed k b && hasBackslash r.rawPath) = false ∧
      (listed k b && hasDotSegmentParameter r.path) = false ∧
      (listed k b && hasDoubleEncoding r.path) = false ∧
      allowOK k.allow r = true ∧ allowOK b.allow r = true ∧
      (listed k b && hasMethodOverride r) = false ∧
      (listed k b && hasMethodOverrideParameter r.query) = false ∧
      ∀ hd ∈ r.headers, carries value hd.2 = false := by
  obtain ⟨hl, hk, hka, hba⟩ := no_widen h
  unfold check at h
  split at h
  · cases h
  rename_i bk ha
  rw [ite_ok_iff] at h
  obtain ⟨hcar, hbk⟩ := h
  have hfresh : ∀ hd ∈ r.headers, carries value hd.2 = false := by simpa using hcar
  cases hbk
  unfold admit at ha
  rw [ite_ok_iff] at ha
  obtain ⟨-, ha⟩ := ha
  split at ha
  · cases ha
  rename_i b' _
  split at ha
  · cases ha
  rename_i k' _
  simp only [ite_ok_iff] at ha
  have hok : (Except.ok (b', k') : Except String (Binding × Kind)) = .ok (b, k) := by
    ok_of_refusals ha
  cases hok
  refine ⟨hl, hk, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, hka, hba, ?_, ?_, hfresh⟩ <;>
    (simp_all; try ok_of_refusals ha)

/-- `rewriteReq` succeeds exactly when `decideReq` allows: a swap happens exactly when the
decision allows. -/
theorem rewrite_some_iff_allow (rules : Rules) (g : Grant) (value : String) (r : Request) :
    (rewriteReq rules g value r).isSome = (decideReq rules g value r == .allow) := by
  unfold rewriteReq decideReq
  split <;> rfl

/-- The swap never touches a header's name, whichever branch it takes. -/
theorem swapHeader_fst (allowed : List String) (p value : String) (h : String × String) :
    (swapHeader allowed p value h).1 = h.1 := by
  simp only [swapHeader]; try (split <;> rfl)

/-- A header whose name the kind does not list comes out of the swap as it went in. -/
theorem swapHeader_of_not_allowed {allowed : List String} {p value : String}
    {h : String × String} (hn : allowed.contains (lowerAscii h.1) = false) :
    swapHeader allowed p value h = h := by
  simp only [swapHeader, hn, Bool.false_eq_true, ite_false]

/-- The model's `keepHeader` is the filter `withoutCipherRepository` writes out. -/
theorem filter_keepHeader (hs : List (String × String)) :
    hs.filter keepHeader = withoutCipherRepository hs := rfl

/-- T1 (structural form): the rewrite answers the request that came in without its
`Cipher-Repository` headers, header for header, at every position. The method, the query and
the body are the ones that came in; the answer has as many headers as the incoming request
has headers not named `Cipher-Repository`; the header at each position has the name the kept
header at that position had; where that name is not one the kind lists, the whole pair is the
kept pair, byte for byte; and no header of the answer is named `Cipher-Repository`, in any
case spelling.

Every clause is pinned by position, not by "some input header of the same name": a rewrite
that dropped, repeated or reordered the headers of one name, or that appended anything to the
method, would answer a request this statement does not describe, which is what requirement R8
and check k15 hold the rewrite to. The six forwarding headers the proxy removes at a private
destination are removed outside this model, after the rewrite. -/
theorem T1_structure {rules : Rules} {g : Grant} {value : String} {r r' : Request}
    (h : rewriteReq rules g value r = some r') :
    ∃ b k, lookup rules g.secret = some b ∧ kindOf rules b = some k ∧
      r'.query = r.query ∧ r'.body = r.body ∧ r'.method = r.method ∧
      r'.headers.length = (withoutCipherRepository r.headers).length ∧
      (∀ (i : Nat) (hi : i < (withoutCipherRepository r.headers).length)
          (hi' : i < r'.headers.length),
        r'.headers[i].1 = (withoutCipherRepository r.headers)[i].1 ∧
          ((allowedHeaders k).contains (lowerAscii (withoutCipherRepository r.headers)[i].1) = false →
            r'.headers[i] = (withoutCipherRepository r.headers)[i])) ∧
      ∀ hd ∈ r'.headers, lowerAscii hd.1 ≠ "cipher-repository" := by
  unfold rewriteReq at h
  split at h
  · rename_i bk hc
    cases h
    dsimp only [swap]
    obtain ⟨hl, hk, -⟩ := check_ok hc
    refine ⟨bk.1, bk.2, hl, hk, rfl, rfl, rfl, by simp [filter_keepHeader], ?_, ?_⟩
    · intro i hi hi'
      simp only [List.getElem_map, filter_keepHeader]
      exact ⟨swapHeader_fst _ _ _ _, fun hn => swapHeader_of_not_allowed hn⟩
    · intro hd hm
      obtain ⟨h0, hm0, rfl⟩ := List.mem_map.mp hm
      rw [swapHeader_fst]
      have hkeep := (List.mem_filter.mp hm0).2
      simpa [keepHeader, cipherRepositoryHeader] using hkeep
  · cases h

/-- T1: when `rewriteReq` answers a request, its query and its body are the ones that came
in, and every header of the answer that `carries` the value has a name the kind's header list
holds. There is no hypothesis beyond the rewrite: `check` refuses a request that already
carries the value, and `carries` is false for the empty value, so neither a freshness
hypothesis nor a hypothesis about the value is needed. -/
theorem T1 {rules : Rules} {g : Grant} {value : String} {r r' : Request}
    (h : rewriteReq rules g value r = some r') :
    ∃ b k, lookup rules g.secret = some b ∧ kindOf rules b = some k ∧
      r'.query = r.query ∧ r'.body = r.body ∧
      ∀ hd ∈ r'.headers, carries value hd.2 = true →
        (allowedHeaders k).contains (lowerAscii hd.1) = true := by
  unfold rewriteReq at h
  split at h
  · rename_i bk hc
    cases h
    dsimp only [swap]
    obtain ⟨hl, hk, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, hfresh⟩ := check_ok hc
    refine ⟨bk.1, bk.2, hl, hk, rfl, rfl, ?_⟩
    intro hd hm hcar
    obtain ⟨h0, hm0, rfl⟩ := List.mem_map.mp hm
    have hin : h0 ∈ r.headers := (List.mem_filter.mp hm0).1
    rw [swapHeader_fst]
    cases hc' : (allowedHeaders bk.2).contains (lowerAscii h0.1)
    · rw [swapHeader_of_not_allowed hc', hfresh h0 hin] at hcar
      cases hcar
    · rfl
  · cases h

/-- T2: a rewrite happens only on a CONNECT host the name's kind binds, only on port 443 of
that host, only when the TLS name and the Host header both equal that host, and only on a path
that holds no dot segment. When the kind or the binding has an `allow` list (`listed`), it also
happens only on a path that holds no empty segment, no dot segment with a `;` parameter and no
escaped `/`, `.`, `\` or `%` once decoded, and that the command sent with no encoded slash and no
backslash, and only on a request that carries no method override header and no method override
parameter.
The answer goes to the same host, port, TLS name and Host, on the same path as the command sent
it, with the same query.

The port is part of the statement because every name compared here carries none, so 443 is
the only port the rules speak about. The path rules are part of it because an `allow` prefix
bounds the path the service will read, and a path a reader resolves, merges or decodes into
another path is one the airlock carries none of under a list. The method override header and
parameter are part of it because `allowOK` reads the method on the request line, and a service
that reads either acts on another method; with neither `allow` list every path and every method
is allowed already. -/
theorem T2 {rules : Rules} {g : Grant} {value : String} {r r' : Request}
    (h : rewriteReq rules g value r = some r') :
    ∃ b k, lookup rules g.secret = some b ∧ kindOf rules b = some k ∧
      hostBound k.hostList r.connectHost = true ∧
      r.connectPort = 443 ∧ r.sni = r.connectHost ∧ r.hostHeader = r.connectHost ∧
      hasDotSegment r.path = false ∧ (listed k b && hasEmptySegment r.path) = false ∧
      (listed k b && hasEncodedSlash r.rawPath) = false ∧
      (listed k b && hasBackslash r.rawPath) = false ∧
      (listed k b && hasDotSegmentParameter r.path) = false ∧
      (listed k b && hasDoubleEncoding r.path) = false ∧
      (listed k b && hasMethodOverride r) = false ∧
      (listed k b && hasMethodOverrideParameter r.query) = false ∧
      r'.connectHost = r.connectHost ∧ r'.connectPort = r.connectPort ∧ r'.sni = r.sni ∧
      r'.hostHeader = r.hostHeader ∧ r'.path = r.path ∧ r'.rawPath = r.rawPath ∧
      r'.query = r.query := by
  unfold rewriteReq at h
  split at h
  · rename_i bk hc
    cases h
    obtain ⟨hl, hk, -, hb, hp, hs, hh, hd, he, hx, hbs, hdp, hde, -, -, hm, hq, -⟩ := check_ok hc
    exact ⟨bk.1, bk.2, hl, hk, hb, hp, hs, hh, hd, he, hx, hbs, hdp, hde, hm, hq, rfl, rfl, rfl,
      rfl, rfl, rfl, rfl⟩
  · cases h

/-- T4: every kind of a valid rules file names a host, every inline rule names a host, and
every name of a valid file is decided under a kind that names a host. A kind binds its
credential to its hosts, and one that names none would hold every value of the kind back and
carry it nowhere, so `validate` refuses one rather than leaving `check` to refuse every
request for it. -/
theorem T4 {rules : Rules} (hv : validate rules = true) :
    (∀ k ∈ rules.kinds, k.hostList ≠ []) ∧
      (∀ b ∈ rules.names, ∀ k, b.inline = some k → k.hostList ≠ []) ∧
      ∀ b ∈ rules.names, ∃ k, kindOf rules b = some k ∧ k.hostList ≠ [] := by
  simp only [validate, Bool.and_eq_true, List.all_eq_true] at hv
  obtain ⟨⟨⟨-, hkinds⟩, -⟩, hnames⟩ := hv
  have hk : ∀ k ∈ rules.kinds, k.hostList ≠ [] := by
    intro k hm hnil
    have := hkinds k hm
    simp [hostsOK, hnil] at this
  have hi : ∀ b ∈ rules.names, ∀ k, b.inline = some k → k.hostList ≠ [] := by
    intro b hm k hin hnil
    have := hnames b hm
    simp [hin, hostsOK, hnil] at this
  refine ⟨hk, hi, ?_⟩
  intro b hm
  cases hin : b.inline with
  | some k => exact ⟨k, by simp [kindOf, hin], hi b hm k hin⟩
  | none =>
    have hdecl := hnames b hm
    simp only [hin, List.contains_iff_mem, List.mem_map] at hdecl
    obtain ⟨k0, hk0, hname⟩ := hdecl.2
    have hsome : (rules.kinds.find? (·.name == b.kind)).isSome := by
      rw [List.find?_isSome]
      exact ⟨k0, hk0, by simp [hname]⟩
    obtain ⟨k, hfind⟩ := Option.isSome_iff_exists.mp hsome
    exact ⟨k, by simp [kindOf, rulesKind, hin, hfind], hk k (List.mem_of_find?_eq_some hfind)⟩

/-! ## The policy load's rules

`checkKind` and `covers` run when the policy loads: `CheckKind` holds each kind of the profiles
file to its rules, and the load holds each profile's rows to its kind's `allow` by `Covers`
(`Outside` answers the rows it does not cover). `covers_sound` is the promise that rule makes: a
profile whose rows `covers` accepts allows no request that its kind refuses. `validate_iff` ties
`validate`, which `T4` reads, to `validateError`, the copy of Go's `Validate`. -/

/-- The ASCII fold of a host is empty only for the empty host: a row whose host folds to nothing
names no host. -/
theorem lowerAscii_eq_empty {s : String} : lowerAscii s = "" ↔ s = "" := by
  constructor
  · intro h
    have := congrArg String.length h
    simp only [lowerAscii, String.length_map] at this
    exact String.length_eq_zero_iff.mp this
  · rintro rfl
    apply String.ext
    simp [lowerAscii]

/-- A prefix of a prefix holds what the prefix holds, at a `/` boundary as `prefixOK` reads one:
the old row's prefix holds the new row's prefix, the new row's prefix holds the path, so the old
row's prefix holds the path. -/
theorem prefixOK_trans {a b c : String} (h1 : prefixOK a b = true) (h2 : prefixOK b c = true) :
    prefixOK a c = true := by
  simp only [prefixOK, Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq,
    List.isPrefixOf_iff_prefix] at h1 h2 ⊢
  obtain ⟨hab, hab'⟩ := h1
  obtain ⟨hbc, hbc'⟩ := h2
  refine ⟨hab.trans hbc, ?_⟩
  rcases hab' with (hlen | hslash) | hnext
  · have heq := hab.eq_of_length hlen.symm
    rw [heq]
    exact hbc'
  · exact Or.inl (Or.inr hslash)
  · right
    obtain ⟨t, ht⟩ := hbc
    have hle : a.toList.length ≤ b.toList.length := hab.length_le
    rw [← ht, List.drop_append_of_le_length hle]
    cases hd : List.drop a.toList.length b.toList with
    | nil => simp [hd] at hnext
    | cons x xs => simp_all

/-- A row `checkRow` takes names a route: `checkRow` refuses a row `routeError` names no route
for before it reads anything else. -/
theorem routeValid_of_checkRow {a : Allow} (h : (checkRow a).isNone = true) :
    routeValid a = true := by
  unfold checkRow at h
  unfold routeValid
  by_cases hr : (routeError a).isEmpty = true
  · exact hr
  · simp [hr] at h

/-- When the route of `o` covers the route of `row` (`coversRoute`), every path and query `row`'s
route holds, `o`'s route holds: a prefix holds an exact path or a prefix it holds, and an exact
row of no query, or of `row`'s query, holds `row`'s exact path with the query `row` requires. -/
theorem coversRoute_path {o row : Allow} {r : Request} (hc : coversRoute o row = true)
    (hr : (if row.pathExact.isEmpty then prefixOK row.pathPrefix r.path
      else row.pathExact == r.path && (row.queryExact.isNone || row.queryExact == some r.query)) = true) :
    (if o.pathExact.isEmpty then prefixOK o.pathPrefix r.path
      else o.pathExact == r.path && (o.queryExact.isNone || o.queryExact == some r.query)) = true := by
  unfold coversRoute allowPath at hc
  by_cases ho : o.pathExact.isEmpty = true
  · rw [if_pos ho] at hc ⊢
    by_cases hre : row.pathExact.isEmpty = true
    · rw [if_pos hre] at hc hr
      exact prefixOK_trans hc hr
    · rw [if_neg hre] at hc hr
      simp only [Bool.and_eq_true, beq_iff_eq] at hr
      rw [← hr.1]
      exact hc
  · rw [if_neg ho] at hc ⊢
    simp only [Bool.and_eq_true, beq_iff_eq, Bool.or_eq_true] at hc ⊢
    obtain ⟨hpe, hq⟩ := hc
    have hre : ¬row.pathExact.isEmpty = true := by rw [← hpe]; exact ho
    rw [if_neg hre] at hr
    simp only [Bool.and_eq_true, beq_iff_eq, Bool.or_eq_true] at hr
    obtain ⟨hrp, hrq⟩ := hr
    refine ⟨hpe.trans hrp, ?_⟩
    rcases hq with hn | heq
    · exact Or.inl hn
    · rw [heq]
      exact hrq

/-- One row of `old` that `covers` names for `row` allows every request `row` allows: the same
method, a host that is none or `row`'s own, a route `routeValid` takes, and a route that covers
`row`'s. -/
theorem covers_row {o row : Allow} {r : Request}
    (hm : o.method = row.method)
    (hh : (o.host.getD "").isEmpty = true ∨ lowerAscii (o.host.getD "") = lowerAscii (row.host.getD ""))
    (hv : routeValid o = true) (hc : coversRoute o row = true) (hr : rowOK row r = true) :
    rowOK o r = true := by
  unfold rowOK at hr ⊢
  simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq] at hr ⊢
  obtain ⟨⟨⟨hrm, hrh⟩, -⟩, hrp⟩ := hr
  refine ⟨⟨⟨hm.trans hrm, ?_⟩, hv⟩, coversRoute_path hc hrp⟩
  rcases hh with ho | ho
  · exact Or.inl ho
  · rcases hrh with hre | hre
    · left
      rw [String.isEmpty_iff] at hre ⊢
      rw [hre, lowerAscii_eq_empty.mpr rfl, lowerAscii_eq_empty] at ho
      exact ho
    · right; rw [ho]; exact hre

/-- Covers is sound: a profile whose every row `covers` accepts against its kind's `allow`
allows no request that its kind's `allow` refuses. -/
theorem covers_sound {kindAllow : Option (List Allow)} {rows : List Allow}
    (hc : ∀ row ∈ rows, covers kindAllow row = true) {r : Request}
    (ha : allowOK (some rows) r = true) : allowOK kindAllow r = true := by
  cases kindAllow with
  | none => rfl
  | some os =>
    simp only [allowOK, List.any_eq_true] at ha ⊢
    obtain ⟨row, hrow, hok⟩ := ha
    have := hc row hrow
    simp only [covers, List.any_eq_true, Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq] at this
    obtain ⟨-, o, ho, ⟨⟨⟨hchk, hm⟩, hh⟩, -⟩, hcr⟩ := this
    exact ⟨o, ho, covers_row hm hh (routeValid_of_checkRow hchk) hcr hok⟩

def operationAllows (bodyOK : String → Prop) (operation : String) : Prop :=
  operation = "" ∨ bodyOK operation

def allowWithBody (bodyOK : String → Prop) (rows : Option (List Allow)) (r : Request) : Prop :=
  match rows with
  | none => True
  | some rows => ∃ row ∈ rows, rowOK row r = true ∧ operationAllows bodyOK row.operation

theorem covers_body_sound (bodyOK : String → Prop) {kindAllow : Option (List Allow)}
    {rows : List Allow} (hc : ∀ row ∈ rows, covers kindAllow row = true) {r : Request}
    (ha : allowWithBody bodyOK (some rows) r) : allowWithBody bodyOK kindAllow r := by
  cases kindAllow with
  | none => trivial
  | some os =>
    obtain ⟨row, hrow, hr, hb⟩ := ha
    have h := hc row hrow
    simp only [covers, List.any_eq_true, Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq] at h
    obtain ⟨-, o, ho, ⟨⟨⟨hchk, hm⟩, hh⟩, hop⟩, hcr⟩ := h
    refine ⟨o, ho, covers_row hm hh (routeValid_of_checkRow hchk) hcr hr, ?_⟩
    rcases hop with hempty | heq
    · exact Or.inl (String.isEmpty_iff.mp hempty)
    · simpa only [heq] using hb

theorem selected_operation_preserves_kind {rules : Rules} {g : Grant} {r : Request}
    {b : Binding} {k : Kind} (hl : lookup rules g.secret = some b)
    (hk : kindOf rules b = some k) (bodyClassifies : String → Prop)
    (passesBodyCheck : String → Bool)
    (bodyCheckerContract : ∀ op, passesBodyCheck op = true → operationAllows bodyClassifies op)
    (accepted : passesBodyCheck (operationFor rules g r) = true) :
    operationAllows bodyClassifies (listOperation r (k.allow.getD []) "") := by
  let kindOp := listOperation r (k.allow.getD []) ""
  change operationAllows bodyClassifies kindOp
  by_cases h : kindOp.isEmpty = true
  · exact Or.inl (String.isEmpty_iff.mp h)
  · have hselected : operationFor rules g r = kindOp := by
      have hkind : (listOperation r (k.allow.getD []) "").isEmpty ≠ true := h
      simp [operationFor, hl, hk, hkind, kindOp]
    rw [← hselected]
    exact bodyCheckerContract _ accepted

/-- `outside` answers nothing exactly when `covers` accepts every row. -/
theorem outside_eq_none_iff (old : Option (List Allow)) (rows : List Allow) :
    outside old rows = none ↔ ∀ row ∈ rows, covers old row = true := by
  induction rows with
  | nil => simp [outside]
  | cons row rest ih =>
    simp only [outside, List.mem_cons, forall_eq_or_imp]
    by_cases hc : covers old row = true
    · simp [hc, ih]
    · simp [hc]

/-- Go's `hostsOK` answers no refusal exactly when `hostsOK`, the Boolean `validate` reads,
holds. -/
theorem hostsOKError_eq_none (at_ : String) (hs : List String) :
    hostsOKError at_ hs = none ↔ hostsOK hs = true := by
  unfold hostsOKError hostsOK
  cases hs with
  | nil => simp
  | cons h t =>
    simp only [List.isEmpty_cons, Bool.false_eq_true, ite_false, Bool.not_false, Bool.true_and]
    cases hf : (h :: t).find? (!hostShapeOK ·) with
    | some x =>
      have hx := List.find?_some hf
      have hm := List.mem_of_find?_eq_some hf
      simp only [reduceCtorEq, false_iff, List.all_eq_true]
      intro hall
      have := hall x hm
      simp_all
    | none =>
      rw [List.find?_eq_none] at hf
      simp only [true_iff, List.all_eq_true]
      intro x hx
      simpa using hf x hx

/-- `namesUnique` of a list read one name at a time. -/
theorem namesUnique_cons (n : String) (ns : List String) :
    namesUnique (n :: ns) = true ↔ n ∉ ns ∧ namesUnique ns = true := by
  simp [namesUnique]

/-- Go's `checkRoutes` answers no refusal exactly when every row names a route. -/
theorem checkRoutes_eq_none (i : Nat) (rows : List Allow) :
    checkRoutes i rows = none ↔ rows.all routeValid = true := by
  induction rows generalizing i with
  | nil => simp [checkRoutes]
  | cons a rest ih =>
    simp only [checkRoutes, List.all_cons, Bool.and_eq_true]
    by_cases h : (routeError a).isEmpty = true
    · simp [h, ih, routeValid]
    · simp [h, routeValid]

/-- The rows of a list name routes exactly when `checkRoutes` refuses none of them. -/
theorem routesValid_iff (rows : Option (List Allow)) :
    routesValid rows = true ↔ checkRoutes 0 (rows.getD []) = none :=
  (checkRoutes_eq_none 0 (rows.getD [])).symm

/-- `checkRoutes` refuses a row exactly when some row names no route. -/
theorem routesValid_false {rows : Option (List Allow)} {e : String}
    (h : checkRoutes 0 (rows.getD []) = some e) : routesValid rows = false := by
  cases hv : routesValid rows
  · rfl
  · rw [(routesValid_iff rows).mp hv] at h; cases h

/-- `hostsOKError` refuses exactly when `hostsOK` is false. -/
theorem hostsOK_false {at_ : String} {hs : List String} {e : String}
    (h : hostsOKError at_ hs = some e) : hostsOK hs = false := by
  cases hh : hostsOK hs
  · rfl
  · rw [(hostsOKError_eq_none _ _).mpr hh] at h; cases h

/-- The first loop of `validateError` answers its names exactly when no kind repeats a name seen
before it or one after it, and each kind's name is one lowercase word, its hosts pass and its rows
name routes. -/
theorem validateKinds_ok (i : Nat) (seen : List String) (ks : List Kind) :
    (∃ s, validateKinds i seen ks = .ok s) ↔
      (∀ k ∈ ks, k.name ∉ seen) ∧ namesUnique (ks.map (·.name)) = true ∧
        ks.all (fun k => kindNameOK k.name && hostsOK k.hostList && routesValid k.allow) = true := by
  induction ks generalizing i seen with
  | nil => simp [validateKinds, namesUnique]
  | cons k ks ih =>
    simp only [validateKinds]
    by_cases hs : seen.contains k.name = true
    · simp only [hs, ite_true]
      have : k.name ∈ seen := List.contains_iff_mem.mp hs
      simp [this]
    · simp only [hs, Bool.false_eq_true, ite_false]
      have hns : k.name ∉ seen := fun h => hs (List.contains_iff_mem.mpr h)
      by_cases hn : kindNameOK k.name = true
      · simp only [hn, Bool.not_true, Bool.false_eq_true, ite_false]
        cases he : hostsOKError s!"kinds[{i}] {goQuote k.name}" k.hostList with
        | some e =>
          simp [hostsOK_false he]
        | none =>
          have hok := (hostsOKError_eq_none _ _).mp he
          cases hr : checkRoutes 0 (k.allow.getD []) with
          | some e =>
            simp [routesValid_false hr]
          | none =>
            have hrv : routesValid k.allow = true := (routesValid_iff k.allow).mpr hr
            dsimp only
            rw [ih]
            simp only [List.mem_cons, forall_eq_or_imp, not_or, List.map_cons, namesUnique_cons,
              List.all_cons, hn, hok, hrv, Bool.and_self, Bool.true_and, List.mem_map]
            constructor
            · rintro ⟨h1, h2, h3⟩
              refine ⟨⟨hns, fun k' hk' => (h1 k' hk').2⟩, ⟨?_, h2⟩, h3⟩
              rintro ⟨k', hk', hname⟩
              exact (h1 k' hk').1 hname
            · rintro ⟨⟨-, h1⟩, ⟨h2, h3⟩, h4⟩
              exact ⟨fun k' hk' => ⟨fun hname => h2 ⟨k', hk', hname⟩, h1 k' hk'⟩, h3, h4⟩
      · simp [hn]

/-- What the first loop of `validateError` answers: every kind's name, after the names seen
before. -/
theorem validateKinds_eq {i : Nat} {seen : List String} {ks : List Kind} {s : List String}
    (h : validateKinds i seen ks = .ok s) : s = (ks.map (·.name)).reverse ++ seen := by
  induction ks generalizing i seen with
  | nil => simp [validateKinds] at h; simp [h]
  | cons k ks ih =>
    simp only [validateKinds] at h
    split at h
    · cases h
    split at h
    · cases h
    split at h
    · cases h
    split at h
    · cases h
    rw [ih h]
    simp

/-- The condition `validate` puts on one binding, which the second loop of `validateError` reads
as its own refusals. -/
def bindingOK (declared : List String) (b : Binding) : Bool :=
  routesValid b.allow &&
    (match b.inline with
     | some k => b.kind.isEmpty && hostsOK k.hostList && routesValid k.allow
     | none => declared.contains b.kind)

/-- The second loop of `validateError` answers no refusal exactly when no binding repeats a name
seen before it or one after it, and each binding passes `bindingOK`. -/
theorem validateNames_none (declared : List String) (i : Nat) (seen : List String) (bs : List Binding) :
    validateNames declared i seen bs = none ↔
      (∀ b ∈ bs, b.name ∉ seen) ∧ namesUnique (bs.map (·.name)) = true ∧
        bs.all (bindingOK declared) = true := by
  induction bs generalizing i seen with
  | nil => simp [validateNames, namesUnique]
  | cons b bs ih =>
    simp only [validateNames]
    by_cases hs : seen.contains b.name = true
    · have : b.name ∈ seen := List.contains_iff_mem.mp hs
      simp [this]
    · have hns : b.name ∉ seen := fun h => hs (List.contains_iff_mem.mpr h)
      simp only [hs, Bool.false_eq_true, ite_false]
      have hrest : ∀ (P : Prop), (P ↔ validateNames declared (i + 1) (b.name :: seen) bs = none) →
          ((P ∧ bindingOK declared b = true) ↔
            ((∀ b' ∈ b :: bs, b'.name ∉ seen) ∧ namesUnique ((b :: bs).map (·.name)) = true ∧
              (b :: bs).all (bindingOK declared) = true)) := by
        intro P hP
        rw [hP, ih]
        simp only [List.mem_cons, forall_eq_or_imp, not_or, List.map_cons, namesUnique_cons,
          List.all_cons, Bool.and_eq_true, List.mem_map]
        constructor
        · rintro ⟨⟨h1, h2, h3⟩, hb⟩
          refine ⟨⟨hns, fun b' hb' => (h1 b' hb').2⟩, ⟨?_, h2⟩, hb, h3⟩
          rintro ⟨b', hb', hname⟩
          exact (h1 b' hb').1 hname
        · rintro ⟨⟨-, h1⟩, ⟨h2, h3⟩, hb, h4⟩
          exact ⟨⟨fun b' hb' => ⟨fun hname => h2 ⟨b', hb', hname⟩, h1 b' hb'⟩, h3, h4⟩, hb⟩
      have hbad : bindingOK declared b = false →
          ¬((∀ b' ∈ b :: bs, b'.name ∉ seen) ∧ namesUnique ((b :: bs).map (·.name)) = true ∧
            (b :: bs).all (bindingOK declared) = true) := by
        rintro hb ⟨-, -, hall⟩
        simp [List.all_cons, hb] at hall
      have hgood : bindingOK declared b = true →
          (validateNames declared (i + 1) (b.name :: seen) bs = none ↔
            ((∀ b' ∈ b :: bs, b'.name ∉ seen) ∧ namesUnique ((b :: bs).map (·.name)) = true ∧
              (b :: bs).all (bindingOK declared) = true)) := by
        intro hb
        have := hrest (validateNames declared (i + 1) (b.name :: seen) bs = none) Iff.rfl
        simpa only [hb, and_true] using this
      cases hin : b.inline with
      | some k =>
        by_cases hk : b.kind = ""
        · simp only [Option.isSome_some, hk, bne_self_eq_false, Bool.and_false,
            Bool.false_eq_true, ite_false, Option.isNone_some, Bool.false_and]
          cases hr : checkRoutes 0 (b.allow.getD []) with
          | some e =>
            have hb : bindingOK declared b = false := by simp [bindingOK, routesValid_false hr]
            simp only [reduceCtorEq, false_iff]
            exact hbad hb
          | none =>
            have hrb : routesValid b.allow = true := (routesValid_iff b.allow).mpr hr
            dsimp only
            cases he : hostsOKError s!"names[{i}] {goQuote b.name}" k.hostList with
            | some e =>
              have hb : bindingOK declared b = false := by
                simp [bindingOK, hin, hostsOK_false he]
              simp only [reduceCtorEq, false_iff]
              exact hbad hb
            | none =>
              have hok := (hostsOKError_eq_none _ _).mp he
              cases hr2 : checkRoutes 0 (k.allow.getD []) with
              | some e =>
                have hb : bindingOK declared b = false := by
                  simp [bindingOK, hin, routesValid_false hr2]
                simp only [reduceCtorEq, false_iff]
                exact hbad hb
              | none =>
                have hrk : routesValid k.allow = true := (routesValid_iff k.allow).mpr hr2
                exact hgood (by simp [bindingOK, hin, hk, hrb, hok, hrk])
        · have hne : (b.kind != "") = true := by simpa using hk
          have hb : bindingOK declared b = false := by
            simp [bindingOK, hin, String.isEmpty_iff, hk]
          simp only [Option.isSome_some, hne, Bool.and_self, ite_true, reduceCtorEq, false_iff]
          exact hbad hb
      | none =>
        simp only [Option.isSome_none, Bool.false_and, Bool.false_eq_true, ite_false,
          Option.isNone_none, Bool.true_and]
        by_cases hd : declared.contains b.kind = true
        · simp only [hd, Bool.not_true, Bool.false_eq_true, ite_false]
          cases hr : checkRoutes 0 (b.allow.getD []) with
          | some e =>
            have hb : bindingOK declared b = false := by simp [bindingOK, routesValid_false hr]
            simp only [reduceCtorEq, false_iff]
            exact hbad hb
          | none =>
            have hrb : routesValid b.allow = true := (routesValid_iff b.allow).mpr hr
            exact hgood (by simp only [bindingOK, hin, hrb, hd, Bool.and_self])
        · have hd' : declared.contains b.kind = false := by simpa using hd
          have hb : bindingOK declared b = false := by
            simp only [bindingOK, hin, hd', Bool.and_false]
          simp only [hd, Bool.not_false, ite_true, reduceCtorEq, false_iff]
          exact hbad hb

/-- `validate` is `validateError`'s answer of nothing: the Boolean restatement the proofs read
and the copy of Go's `Validate` that the comparison holds to the Go agree on every rules file. -/
theorem validate_iff (rules : Rules) : validateError rules = none ↔ validate rules = true := by
  unfold validateError
  have hk := validateKinds_ok 0 [] rules.kinds
  simp only [List.not_mem_nil, not_false_eq_true, implies_true, true_and] at hk
  split
  · rename_i e he
    simp only [reduceCtorEq, false_iff]
    intro hv
    simp only [validate, Bool.and_eq_true] at hv
    obtain ⟨⟨⟨h1, h2⟩, -⟩, -⟩ := hv
    obtain ⟨s, hs⟩ := hk.mpr ⟨h1, h2⟩
    rw [hs] at he
    cases he
  · rename_i declared hd
    rw [validateKinds_eq hd, validateNames_none]
    obtain ⟨hu, hall⟩ := hk.mp ⟨declared, hd⟩
    have hv : validate rules = (namesUnique (rules.kinds.map (fun k : Kind => k.name)) &&
        rules.kinds.all (fun k => kindNameOK k.name && hostsOK k.hostList && routesValid k.allow) &&
        namesUnique (rules.names.map (fun b : Binding => b.name)) &&
        rules.names.all (bindingOK (rules.kinds.map (fun k : Kind => k.name)))) := rfl
    have hb : bindingOK ((rules.kinds.map (fun k : Kind => k.name)).reverse ++ []) =
        bindingOK (rules.kinds.map (fun k : Kind => k.name)) := by
      funext b
      unfold bindingOK
      cases b.inline with
      | some k => rfl
      | none =>
        rw [List.append_nil]
        congr 1
        rw [Bool.eq_iff_iff, List.contains_iff_mem, List.contains_iff_mem, List.mem_reverse]
    rw [hv, hu, hall, hb]
    simp only [List.not_mem_nil, not_false_eq_true, implies_true, true_and, Bool.true_and,
      Bool.and_eq_true]

end Airlock
