import Airlock.Model

namespace Airlock

def withoutCipherRepository (hs : List (String × String)) : List (String × String) :=
  hs.filter fun h => lowerAscii h.1 != "cipher-repository"

theorem ite_ok_iff {α : Type} {c : Prop} [Decidable c] {e : String} {x : Except String α}
    {v : α} : ((if c then .error e else x) = .ok v) ↔ (¬c ∧ x = .ok v) := by
  split <;> simp_all

macro "ok_of_refusals" h:ident : tactic =>
  `(tactic| repeat (first | exact $h | replace $h:ident := ($h).2))

theorem no_widen {rules : Rules} {g : Grant} {value : String} {r : Request} {b : Binding}
    {k : Kind} (h : check rules g value r = .ok (b, k)) :
    lookup rules g.secret = some b ∧ kindOf rules b = some k ∧
      allowOK k.allow r = true ∧ allowOK b.allow r = true := by
  unfold check at h
  rw [ite_ok_iff] at h
  obtain ⟨-, h⟩ := h
  split at h
  · cases h
  rename_i b' hl
  split at h
  · cases h
  rename_i k' hk
  simp only [ite_ok_iff] at h
  have hok : (Except.ok (b', k') : Except String (Binding × Kind)) = .ok (b, k) := by
    ok_of_refusals h
  cases hok
  refine ⟨hl, hk, ?_, ?_⟩ <;> simp_all

theorem check_ok {rules : Rules} {g : Grant} {value : String} {r : Request} {b : Binding}
    {k : Kind} (h : check rules g value r = .ok (b, k)) :
    lookup rules g.secret = some b ∧ kindOf rules b = some k ∧ k.hosts ≠ [] ∧
      hostBound k.hosts r.connectHost = true ∧ r.connectPort = 443 ∧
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
  rw [ite_ok_iff] at h
  obtain ⟨-, h⟩ := h
  split at h
  · cases h
  rename_i b' _
  split at h
  · cases h
  rename_i k' _
  simp only [ite_ok_iff] at h
  have hok : (Except.ok (b', k') : Except String (Binding × Kind)) = .ok (b, k) := by
    ok_of_refusals h
  cases hok
  refine ⟨hl, hk, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, hka, hba, ?_, ?_, ?_⟩ <;>
    (simp_all; try ok_of_refusals h)

theorem rewrite_some_iff_allow (rules : Rules) (g : Grant) (value : String) (r : Request) :
    (rewriteReq rules g value r).isSome = (decideReq rules g value r == .allow) := by
  unfold rewriteReq decideReq
  split <;> rfl

theorem swapHeader_fst (allowed : List String) (p value : String) (h : String × String) :
    (swapHeader allowed p value h).1 = h.1 := by
  simp only [swapHeader]; try (split <;> rfl)

theorem swapHeader_of_not_allowed {allowed : List String} {p value : String}
    {h : String × String} (hn : allowed.contains (lowerAscii h.1) = false) :
    swapHeader allowed p value h = h := by
  simp only [swapHeader, hn, Bool.false_eq_true, ite_false]

theorem filter_keepHeader (hs : List (String × String)) :
    hs.filter keepHeader = withoutCipherRepository hs := rfl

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

theorem T2 {rules : Rules} {g : Grant} {value : String} {r r' : Request}
    (h : rewriteReq rules g value r = some r') :
    ∃ b k, lookup rules g.secret = some b ∧ kindOf rules b = some k ∧
      hostBound k.hosts r.connectHost = true ∧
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

theorem T4 {rules : Rules} (hv : validate rules = true) :
    (∀ k ∈ rules.kinds, k.hosts ≠ []) ∧
      (∀ b ∈ rules.names, ∀ k, b.inline = some k → k.hosts ≠ []) ∧
      ∀ b ∈ rules.names, ∃ k, kindOf rules b = some k ∧ k.hosts ≠ [] := by
  simp only [validate, Bool.and_eq_true, List.all_eq_true] at hv
  obtain ⟨⟨⟨-, hkinds⟩, -⟩, hnames⟩ := hv
  have hk : ∀ k ∈ rules.kinds, k.hosts ≠ [] := by
    intro k hm hnil
    have := hkinds k hm
    simp [hostsOK, hnil] at this
  have hi : ∀ b ∈ rules.names, ∀ k, b.inline = some k → k.hosts ≠ [] := by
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
    exact ⟨k, by simp [kindOf, hin, hfind], hk k (List.mem_of_find?_eq_some hfind)⟩

end Airlock
