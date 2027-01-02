import Lean

syntax (name := noteTerm) "note " interpolatedStr(term) : term
macro_rules
  | `(note $text:interpolatedStr) => `(s! $text)
