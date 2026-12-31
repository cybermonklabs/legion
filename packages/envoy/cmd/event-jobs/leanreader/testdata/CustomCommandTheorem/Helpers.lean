import Lean

macro "proves " name:ident : command => `(theorem $name : True := True.intro)
