import InterpNote

#check note "{'"'}"
syntax (name := sayTerm) "say " interpolatedStr(term) : term
macro_rules
  | `(say $text:interpolatedStr) => `(s! $text)
