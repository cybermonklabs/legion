import Cores.TaskGraph.Decide

/-!
# `TaskGraph.Link`: the export Go's `internal/core/taskgraph/leancopy` links

The bytes are those of `core/lean/leancodec`: a `Bool` is one byte, 0 or 1, a count is
an unsigned LEB128 varint, a string is its byte count and its UTF-8 bytes, a list is its count and
its elements, a map is the list of its keys and values, and a struct is its fields in order. A pointer
is the byte 0, or the byte 1 and the value. The comparison needs no proof of this code: Go reads the
answer back, so a field that is lost or swapped here makes the two disagree wherever it changes an
answer. A swap of `cancelled` and `releasing`, which `Decide` treats alike, changes none.
-/

namespace TaskGraph.Link

abbrev Get := StateT (List UInt8) Option

def getBool : Get Bool
  | 0 :: rest => some (false, rest)
  | 1 :: rest => some (true, rest)
  | _ => none

def getCount : Get Nat
  | [] => none
  | b :: rest =>
    if b < 128 then some (b.toNat, rest)
    else (getCount rest).map fun (n, rest) => (b.toNat - 128 + 128 * n, rest)

def getString : Get String := do
  let n ← getCount
  let bytes ← get
  set (bytes.drop n)
  if bytes.length < n then failure
  String.fromUTF8? ⟨(bytes.take n).toArray⟩

def getMany (item : Get α) : Nat → Get (List α)
  | 0 => pure []
  | n + 1 => do pure ((← item) :: (← getMany item n))

def getList (item : Get α) : Get (List α) := do getMany item (← getCount)

def getSettlement : Get TaskSettlement := do pure ⟨← getBool, ← getBool⟩

def getSlot : Get Slot := do
  pure ⟨← getString, ← getString, ← getString, ← getString,
    ← getBool, ← getBool, ← getBool, ← getBool, ← getBool, ← getBool⟩

def getRound : Get FailureRound := do
  pure ⟨← getString, ← getList getString, ← getList getString, ← getList getString, ← getList getString,
    ← getBool⟩

def getAttempt : Get FailureAttempt := do
  pure ⟨← getString, ← getString, ← getString, ← getBool, ← getBool, ← getBool, ← getBool, ← getBool,
    ← getList getString, ← getBool⟩

def getEntry (item : Get α) : Get (String × α) := do pure (← getString, ← item)

def getIssue : Get Issue := do
  pure ⟨← getBool, ← getBool, ← getBool, ← getBool, ← getBool, ← getBool, ← getString,
    ← getList getSlot, ← getList getSettlement, ← getBool,
    ← getList getRound, ← getList (getEntry getAttempt), ← getList (getEntry (getList getString))⟩

def putCount (n : Nat) : List UInt8 :=
  if n < 128 then [n.toUInt8] else (n % 128 + 128).toUInt8 :: putCount (n / 128)

/-- `String.toByteArray` leaks in compiled code of Lean 4.35; `String.toUTF8` does not. -/
def putString (s : String) : List UInt8 := putCount s.toUTF8.size ++ s.toUTF8.data.toList

/-- Go's name of the kind. -/
def kindName : ActionKind → String
  | .selectDefault => "SelectDefault"
  | .launch => "Launch"
  | .release => "Release"
  | .requestClose => "RequestClose"
  | .giveBack => "Return"

def putStrings (l : List String) : List UInt8 := putCount l.length ++ l.flatMap putString

def putRetry : Option Retry → List UInt8
  | none => [0]
  | some r => 1 :: putString r.round ++ putStrings r.findings ++ putStrings r.ci

/-- The actions for one encoded issue, each as its kind's name, its task, its attempt and its retry, or
`none` when the bytes are not exactly one issue. `leanlink` gives each such export a type number, and this
one has one type. -/
@[export cores_taskgraph_decide]
def decideExport (_ : UInt32) (bytes : ByteArray) : Option ByteArray :=
  match getIssue bytes.data.toList with
  | some (issue, []) =>
    let actions := Decide issue
    some ⟨(putCount actions.length ++ actions.flatMap fun a =>
      putString (kindName a.kind) ++ putString a.task ++ putString a.attempt ++ putRetry a.retry).toArray⟩
  | _ => none

end TaskGraph.Link
