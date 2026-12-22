import Cores.Close.Types
import Cores.Close.UnicodeTables

/-!
# `Close.Strings`: the string rules of Go's standard library and of `ghrepo` the close reads

`strings.EqualFold`, `strings.ToLower`, `strings.TrimSpace`, `ghconfig.RepositoryName`,
`ghrepo.Parse`'s acceptance, `ghrepo.Renames.Same` and `record.sameCommit`, each over a Lean
`String`, which holds only UTF-8, as the codec's readers refuse other bytes. Go's case tables are
in `UnicodeTables`, which `TestUnicodeTablesCurrent` writes from Go's `unicode` package and holds
current; `TestRunesAgreeWithLean` holds `toLower`, `toUpper`, `simpleFold` and `isSpace` equal to
Go's on every rune, and fails on a table with one run broken (`Faults.BrokenTable`).
-/

namespace Close

open Unicode

/-- The run of `runs` with the greatest `first` at or below `r`, searched in `runs[lo, hi)`; the
fuel is above the halvings any array of a machine's size needs. -/
def runAt (runs : Array Run) (r : Nat) : Nat → Nat → Nat → Option Run
  | 0, _, _ => none
  | fuel + 1, lo, hi =>
    if hi ≤ lo + 1 then
      match runs[lo]? with
      | some x => if x.first ≤ r then some x else none
      | none => none
    else
      let m := (lo + hi) / 2
      match runs[m]? with
      | some x => if x.first ≤ r then runAt runs r fuel m hi else runAt runs r fuel lo m
      | none => none

/-- The rune `runs` map `c` to, and `c` where no run holds it. -/
def mapRune (runs : Array Run) (c : Char) : Char :=
  let r := c.val.toNat
  match runAt runs r 64 0 runs.size with
  | some x =>
    if r ≤ x.last && (r - x.first) % x.stride == 0 then Char.ofNat ((r : Int) + x.delta).toNat else c
  | none => c

/-- Go's `unicode.ToLower`, over the table `lower` of the runes it changes above ASCII. -/
def toLowerIn (lower : Array Run) (c : Char) : Char :=
  if c.val < 128 then (if 'A' ≤ c && c ≤ 'Z' then Char.ofNat (c.val.toNat + 32) else c)
  else mapRune lower c

/-- Go's `unicode.ToLower`. -/
def toLower : Char → Char := toLowerIn lowerRuns

/-- Go's `unicode.ToUpper`. -/
def toUpper (c : Char) : Char :=
  if c.val < 128 then (if 'a' ≤ c && c ≤ 'z' then Char.ofNat (c.val.toNat - 32) else c)
  else mapRune upperRuns c

/-- Go's `unicode.SimpleFold`, over the lower case table `lower`: the next rune of its orbit where
`orbits` names it, and otherwise its lower case where that is another rune, else its upper case. -/
def simpleFoldIn (lower : Array Run) (c : Char) : Char :=
  match orbits.find? (·.1 == c.val.toNat) with
  | some (_, f) => Char.ofNat f
  | none => if toLowerIn lower c != c then toLowerIn lower c else toUpper c

/-- Go's `unicode.SimpleFold`. -/
def simpleFold : Char → Char := simpleFoldIn lowerRuns

/-- Go's `unicode.IsSpace`. -/
def isSpace (c : Char) : Bool := spaces.contains c.val.toNat

/-- The loop of Go's `strings.EqualFold` over the orbit of `sr` under `simpleFold`, from `r`:
`for r != sr && r < tr { r = unicode.SimpleFold(r) }; return r == tr`. An orbit holds at most
`foldOrbit` runes, so the loop ends within that fuel. -/
def orbitReaches (sr tr : Char) : Nat → Char → Bool
  | 0, r => r == tr
  | fuel + 1, r => if r != sr && r < tr then orbitReaches sr tr fuel (simpleFold r) else r == tr

/-- One rune of `strings.EqualFold`: equal, or ASCII letters of one case pair, or `tr` on the
fold orbit of `sr`, `sr` being the smaller. -/
def runeFoldEq (a b : Char) : Bool :=
  if a == b then true
  else
    let sr := if b < a then b else a
    let tr := if b < a then a else b
    if tr.val < 128 then 'A' ≤ sr && sr ≤ 'Z' && tr.val == sr.val + 32
    else orbitReaches sr tr foldOrbit (simpleFold sr)

def equalFoldList : List Char → List Char → Bool
  | [], [] => true
  | a :: as, b :: bs => runeFoldEq a b && equalFoldList as bs
  | _, _ => false

/-- Go's `strings.EqualFold`. -/
def equalFold (s t : String) : Bool := equalFoldList s.toList t.toList

/-- Go's `strings.ToLower`. -/
def lowerString (s : String) : String := String.ofList (s.toList.map toLower)

/-- Go's `strings.TrimSpace`. -/
def trimSpace (s : String) : String :=
  String.ofList (((s.toList.dropWhile isSpace).reverse.dropWhile isSpace).reverse)

def gitSuffix : List Char := ['.', 'g', 'i', 't']

def hasGitSuffix (cs : List Char) : Bool := 4 ≤ cs.length && cs.drop (cs.length - 4) == gitSuffix

/-- `ghconfig.RepositoryName`: `strings.TrimSuffix(strings.ToLower(repo), ".git")`. -/
def repositoryName (s : String) : String :=
  let cs := (lowerString s).toList
  String.ofList (if hasGitSuffix cs then cs.take (cs.length - 4) else cs)

def asciiAlnum (c : Char) : Bool :=
  ('A' ≤ c && c ≤ 'Z') || ('a' ≤ c && c ≤ 'z') || ('0' ≤ c && c ≤ '9')

/-- `ghrepo`'s `ownerName`: `^[A-Za-z0-9][A-Za-z0-9_-]{0,38}$`. -/
def ownerGrammar : List Char → Bool
  | [] => false
  | c :: cs => asciiAlnum c && cs.length ≤ 38 && cs.all (fun c => asciiAlnum c || c == '_' || c == '-')

/-- `ghrepo`'s `repositoryName`: `^[A-Za-z0-9._-]{1,100}$`. -/
def nameGrammar (cs : List Char) : Bool :=
  1 ≤ cs.length && cs.length ≤ 100 && cs.all (fun c => asciiAlnum c || c == '.' || c == '_' || c == '-')

/-- Whether `ghrepo.Parse` takes `s`: exactly `<owner>/<name>`, both non-empty, with no
whitespace, neither `.` nor `..`, each in GitHub's grammar, and a name that does not end in
`.git`. -/
def parses (s : String) : Bool :=
  let cs := s.toList
  match cs.span (· != '/') with
  | (_, []) => false
  | (owner, _ :: name) =>
    !owner.isEmpty && !name.isEmpty && !name.contains '/' && !cs.any isSpace &&
      owner != ['.'] && owner != ['.', '.'] && name != ['.'] && name != ['.', '.'] &&
      ownerGrammar owner && nameGrammar name && !hasGitSuffix name

/-- `Renames.Partner`: the other name of the pair that holds `name`, compared lowercased. A
`Renames` that `NewRenames` made holds each lowercased name once, so the first pair that holds it
is the one entry Go's map keeps. -/
def partner (renames : List Rename) (name : String) : Option String :=
  let key := lowerString name
  renames.findSome? fun p =>
    if key == lowerString p.from then some p.to
    else if key == lowerString p.to then some p.from
    else none

/-- `Renames.Same`. -/
def same (renames : List Rename) (a b : String) : Bool :=
  equalFold a b ||
    match partner renames a with
    | some p => equalFold p b
    | none => false

/-- `record.sameCommit`: both known and equal, without case. -/
def sameCommit (a b : String) : Bool := a != "" && equalFold a b

end Close
