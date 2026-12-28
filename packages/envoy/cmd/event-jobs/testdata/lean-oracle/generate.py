import itertools
import json
from pathlib import Path
import subprocess
import sys
import tempfile


def fixtures():
    yield 'declarations', 'certain', '''namespace Prism.Core
section Proofs
/-- An ordinary declaration with a label: α. -/
@[simp] private theorem «identity» : True := by sorry
theorem _root_.outside : True := by admit
def model : Prop := sorry
abbrev short : Prop := True
opaque hidden : Nat := sorry
axiom assumption : True
structure Bundle where
  point : Nat
class Witness where
  value : Nat
inductive Shade where
  | light
  | dark
instance named : Inhabited Shade := ⟨Shade.light⟩
instance : Witness := ⟨1⟩
example : True := sorry
end Proofs
end Prism.Core
'''
    yield 'commands', 'certain', '''noncomputable section
universe u v
variable (α : Type u)
open Nat
set_option pp.universes true
attribute [simp] Nat.zero_add
#check (sorry : True)
#reduce (1 + 2)
#print Nat
#eval 1
theorem result : True := True.intro
end
'''
    yield 'quoted-dot', 'certain', 'namespace Prism\ntheorem «left.right» : True := sorry\nend Prism\n'
    yield 'hash-terms', 'either', 'theorem sized (w : Nat) (a : BitVec w) : a + 0#w = a := by sorry\nexample : #v[0] = #v[0] := by sorry\n'
    yield 'indented-hash-command', 'unknown', 'theorem result : True := True.intro\n  #guard_expr (1 : Nat) = (1 : Nat)\n'
    yield 'hash-tactic', 'unknown', '''syntax "fixture_intro" "#" ident : tactic
macro_rules | `(tactic| fixture_intro # $h) => `(tactic| skip)
theorem result : True := by
  fixture_intro #H
  sorry
'''
    yield 'same-line', 'unknown', 'theorem first : True := True.intro theorem second : True := sorry\n'
    yield 'indented-namespace', 'unknown', 'namespace Prism\n  namespace Outer\n    theorem result : True := sorry\n  end Outer\nend Prism\n'
    yield 'weak-namespace', 'unknown', 'with_weak_namespace Prism theorem result : True := sorry\n'
    yield 'wrapped-command', 'unknown', 'open Nat in theorem result : True := sorry\n'
    yield 'open-declaration', 'certain', 'open Nat in\n\ntheorem result : True := sorry\n'
    yield 'open-definition', 'certain', 'open Nat in\n/-- Opens only this declaration. -/\ndef result : Nat := sorry\n'
    yield 'open-namespace', 'unknown', 'open Nat in\nnamespace Prism\ntheorem result : True := sorry\n'
    yield 'open-scoped-declaration', 'unknown', 'namespace Prism\nscoped notation "fixture_value" => 0\nend Prism\nopen scoped Prism in\ndef result : Nat := fixture_value\n'
    yield 'local-tactic-macro', 'certain', '''local macro "fixture_exact" : tactic => `(tactic|
  (exact (show True from True.intro)))
theorem result : True := by fixture_exact
'''
    yield 'local-tactic-placeholder', 'unknown', '''local macro "fixture_pending" : tactic => `(tactic| sorry)
theorem result : True := by fixture_pending
'''
    yield 'local-tactic-stop', 'unknown', '''local macro "fixture_pending" : tactic => `(tactic| stop done)
theorem result : False := by fixture_pending
'''
    yield 'local-tactic-antiquotation', 'unknown', '''local macro "fixture_exact " p:term : tactic => `(tactic| exact $p)
theorem result : True := by fixture_exact True.intro
'''
    yield 'local-term-macro', 'unknown', '''local macro "fixture_exact" : term => `(term| True.intro)
theorem result : True := fixture_exact
'''
    yield 'wrapped-variable', 'unknown', 'variable (a : Nat) in theorem result : a = a := sorry\n'
    yield 'variable-placeholder-default', 'unknown', (
        'variable (k : Nat := sorry)\ntheorem result : k = k := rfl\n')
    yield 'variable-ordinary-default', 'certain', (
        'variable (k : Nat := 0)\ntheorem result : k = k := rfl\n')
    yield 'guard-message', 'unknown', '#guard_msgs (drop warning) in theorem result : True := sorry\n'
    yield 'no-command', 'unknown', 'export Nat (succ_add)\ntheorem result : True := sorry\n'
    yield 'multi-line-variable', 'certain', 'variable\n  (a : Nat)\ntheorem result : a = a := sorry\n'
    yield 'literal-command', 'unknown', '''macro "fixture_witness " key:ident : command => `(theorem $key : True := True.intro)
fixture_witness generated
theorem result : True := sorry
'''
    yield 'identifier-command', 'unknown', '''syntax:max ident " is_witness" : command
macro_rules | `($key:ident is_witness) => `(theorem $key : True := True.intro)
generated is_witness
theorem result : True := sorry
'''
    yield 'local-command', 'unknown', '''section
local elab "fixture_witness " key:ident : command => do
  Lean.Elab.Command.elabCommand (← `(theorem $key : True := True.intro))
fixture_witness generated
end
'''
    yield 'scoped-command', 'unknown', '''namespace Prism
scoped macro "fixture_witness " key:ident : command => `(theorem $key : True := True.intro)
end Prism
open scoped Prism
fixture_witness generated
'''
    yield 'term-boundary-word', 'unknown', '''macro "omit " p:term : term => pure p
theorem result : True := omit sorry
'''
    yield 'term-declaration-word', 'unknown', '''macro "def " p:term : term => pure p
theorem result : True := def sorry
'''
    yield 'alias-command', 'unknown', '''macro "alias " key:ident : command => `(theorem $key : True := True.intro)
theorem result : True := sorry
alias generated
'''
    yield 'midline-lemma', 'unknown', '''macro "lemma " key:ident : command => `(theorem $key : True := True.intro)
theorem result : True := sorry lemma generated
'''
    yield 'mutual', 'unknown', '''mutual
  def even (n : Nat) : Bool := match n with | 0 => true | k + 1 => odd k
  def odd (n : Nat) : Bool := match n with | 0 => false | k + 1 => even k
end
'''
    yield 'module-header', 'unknown', 'module\npublic import Lean\n'
    yield 'prelude-header', 'unknown', 'prelude\nimport Lean\n'
    yield 'meta-header', 'unknown', 'module\nmeta import Lean\n'
    yield 'eval-command', 'unknown', '''open Lean Elab Command
#eval show CommandElabM Unit from do elabCommand (← `(theorem generated : True := True.intro))
theorem result : True := sorry
'''
    yield 'option-and-tactic', 'unknown', 'theorem result : True := by\nset_option pp.universes true in\nsorry\n'
    yield 'stop-tactic', 'unknown', 'theorem result : False := by stop done\n'
    yield 'stop-in-definition', 'unknown', 'def result : Nat := by stop exact 0\n'
    yield 'search-tactic', 'unknown', 'theorem result : True := by apply?\n'
    yield 'exact-search-tactic', 'unknown', 'theorem result : True := by exact?\n'
    yield 'explicit-sorry-axiom', 'unknown', 'theorem result : True := sorryAx True false\n'
    yield 'grind-sorry', 'either', 'theorem result : False := by grind => sorry\n'
    yield 'grind-admit', 'either', 'theorem result : False := by grind => admit\n'
    yield 'derived-extensionality', 'unknown', 'structure Prism where\n  side : Nat\nattribute [ext] Prism\n'
    yield 'early-exit', 'unknown', '#exit\ntheorem result : True := True.intro\n'
    yield 'character-with-bracket', 'certain', "def label : Char := '('\ntheorem result : True := sorry\n"
    yield 'character-with-quote', 'certain', "def label : Char := '\"'\ntheorem result : True := sorry\n"
    yield 'character-with-escape', 'certain', "def label : Char := '\\''\ntheorem result : True := sorry\n"
    yield 'continued-binder', 'certain', 'variable (a : Nat)\n  (b : Nat)\ntheorem result : a + b = a + b := sorry\n'
    yield 'continued-universe', 'unknown', 'universe u\n  v\naxiom carrier : Type v\n'
    yield 'comment-before-command', 'unknown', 'theorem first : True := True.intro\n/- c -/ theorem second : True := sorry\n'
    yield 'separate-attribute', 'certain', '@[simp]\nprivate theorem result : True := sorry\n'
    yield 'instance-priority', 'certain', 'instance (priority := 100) fixtureInhabited : Inhabited (Option Nat) := ⟨none⟩\n'
    yield 'class-inductive', 'unknown', 'class inductive Flag where\n  | on\n  | off\n'
    yield 'namespace-partial-end', 'unknown', 'namespace A.B\ntheorem result : True := sorry\nend B\nend A\n'
    yield 'qualified-declaration', 'certain', 'namespace Prism\ntheorem Inner.result : True := sorry\nend Prism\n'
    yield 'quoted-import', 'certain', 'import «Lean» -- a plain import\n\ntheorem result : True := sorry\n'
    yield 'unnamed-instances', 'certain', (
        'class First where\n  value : Nat\nclass Second where\n  value : Bool\n'
        'instance : First := ⟨0⟩\ninstance : Second := ⟨true⟩\n')
    yield 'column-zero-match-arm', 'unknown', 'def result : Nat → Nat\n| 0 => sorry\n| n + 1 => n\n'
    yield 'deriving-command', 'unknown', 'inductive Tone where\n  | high\n  | low\nderiving Repr\n'
    yield 'module-doc', 'certain', '/-! Sample module documentation. -/\ntheorem result : True := sorry\n'
    yield 'crlf', 'certain', 'namespace Prism\r\ntheorem result : True := sorry\r\nend Prism\r\n'
    yield 'attribute-in', 'unknown', 'theorem helper : True := True.intro\nattribute [local simp] helper in\ntheorem result : True := sorry\n'
    yield 'check-in', 'unknown', '#check Nat in\ntheorem result : True := sorry\n'
    yield 'namespace-in', 'unknown', 'namespace Prism in\ntheorem result : True := sorry\n'
    yield 'nested-check-binder', 'certain', '#check (show IO Unit from do for x in [1] do IO.println x)\n'
    yield 'tactic-branches', 'either', '''theorem result : True ∧ True := by
  constructor
  · sorry
  · admit
'''
    yield 'tactic-alternatives', 'either', 'theorem result : True := by first | sorry | exact True.intro\n'
    yield 'empty', 'certain', '-- sorry\n'
    yield 'unfinished-comment', 'unknown', '/- not closed\n'
    yield 'unfinished-string', 'unknown', 'def label := "not closed\n'
    yield 'unknown-command', 'unknown', 'fixture_unknown sorry\n'
    yield 'invalid-lemma', 'unknown', 'lemma result : True := sorry\n'
    yield 'wrong-end', 'unknown', 'namespace P\ntheorem result : True := sorry\nend Q\n'
    yield 'term-quotes', 'unknown', '''open Lean Elab Command
def quoted : CommandElabM Syntax := `(term| sorry)
'''
    for word in ('constant', 'local', 'scoped', 'universes', 'lemma', 'omit'):
        yield f'identifier-{word}', 'either', f'theorem result («{word}» : Nat) : «{word}» = «{word}» := by sorry\n'
        yield f'bare-identifier-{word}', 'either', f'theorem result ({word} : Nat) : {word} = {word} := by sorry\n'
    for command, indent in itertools.product(('set_option pp.universes true', 'open Nat'), ('', '  ', '    ')):
        yield f'wrapped-tactic-{command.split()[0]}-{len(indent)}', 'unknown', f'theorem result : True := by\n{indent}{command} in\n{indent}  sorry\n'
    for text_kind, proof in itertools.product(('plain', 'raw', 'interpolated', 'nested-comment'), ('sorry', 'by admit', 'True.intro')):
        decoys = {
            'plain': 'def label : String := "sorry theorem #check admit"\n',
            'raw': 'def label : String := r#"sorry theorem #check admit"#\n',
            'interpolated': 'def label : String := s!"sorry {(sorry : Nat)}"\n',
            'nested-comment': '/- sorry /- admit -/ theorem #check -/\n',
        }
        yield f'{text_kind}-{proof.replace(" ", "-")}', 'certain', decoys[text_kind] + f'theorem result : True := {proof} -- sorry\n'
    for label, literal in (
        ('raw-no-hash', 'r"quote sorry"'),
        ('raw-two-hashes', 'r##"quote sorry and \\"#"##'),
        ('nested-string', 's!"literal sorry {\"inside sorry\"} {(sorry : Nat)}"'),
        ('string-gap', '"literal sorry\\\n  another line"'),
        ('char', "'s'"),
        ('name-prefix', 'id"literal {sorry}"'),
        ('byte-prefix', 'b"literal {sorry}"'),
    ):
        yield f'literal-{label}', 'unknown' if label.endswith('-prefix') else 'either', (
            (('def b (a : String) := a\n') if label == 'byte-prefix' else '')
            + f'def label := {literal}\ntheorem result : True := sorry\n')
    yield 'message-interpolation', 'either', 'def message : Lean.MessageData := m!"literal {(sorry : Nat)}"\n'
    yield 'format-interpolation', 'either', 'def message : Std.Format := f!"literal {(sorry : Nat)}"\n'
    yield 'message-byte-prefix', 'unknown', (
        'open Lean Elab Command\n'
        'def testMessage (b : Syntax) : CommandElabM Unit := throwErrorAt b"{(sorry : Nat)}"\n')
    yield 'message-name-prefix', 'unknown', (
        'open Lean Elab Command\n'
        'def testMessage (target : Syntax) : CommandElabM Unit := throwErrorAt target"{(sorry : Nat)}"\n')
    yield 'ordinary-version-prefix', 'unknown', (
        'def «v!» (text : String) := text\n'
        'def label := v! "literal {(sorry : Nat)}"\n')
    yield 'ordinary-message-prefix', 'unknown', (
        'def «m!» (text : String) := text\n'
        'def label := m! "literal {(sorry : Nat)}"\n')
    yield 'unambiguous-version-text', 'certain', (
        'def «v!» (text : String) := text\n'
        'def label := v! "1.2.3"\n')
    yield 'open-selection', 'certain', (
        'open Nat (succ zero)\ntheorem witness : succ zero = 1 := sorry\n')
    yield 'open-selection-in', 'unknown', (
        'open Nat (succ) in\n-- a comment between commands\nprivate theorem witness : succ 0 = 1 := sorry\n')
    yield 'open-selection-renaming', 'unknown', (
        'open Nat renaming succ → next\ntheorem witness : next 0 = 1 := rfl\n')
    yield 'option-in-declaration', 'certain', (
        'set_option maxHeartbeats 0 in\n\nprivate theorem witness : True := sorry\n')
    yield 'option-chain', 'certain', (
        'set_option maxHeartbeats 0 in\nopen Nat in\ntheorem witness : succ 0 = 1 := sorry\n')
    yield 'option-in-inspection', 'unknown', (
        'set_option pp.universes true in\n#check Nat\ntheorem witness : True := sorry\n')
    yield 'continued-binder-placeholder', 'unknown', (
        'variable (a : Nat)\n  (k : Nat := sorry)\ntheorem witness : k = k := rfl\n')
    for name, attribute in (('reducible', 'reducible'), ('irreducible', 'irreducible'),
                            ('local-irreducible', 'local irreducible')):
        yield f'attribute-{name}', 'certain', (
            f'def marker : Nat := 1\nattribute [{attribute}] marker\ntheorem witness : marker = marker := sorry\n')
    yield 'attribute-local-instance', 'certain', (
        'def sample : Inhabited Nat := ⟨1⟩\nattribute [local instance] sample\ntheorem witness : True := sorry\n')
    yield 'module-doc-nested', 'certain', (
        'def before := 1\n/-! A sorry is mentioned here.\n/- a nested comment with admit -/ end of note. -/\n'
        'theorem witness : True := sorry\n')
    yield 'module-doc-indented', 'unknown', (
        'def before := 1\n  /-! Indented module documentation with sorry. -/\ntheorem witness : True := sorry\n')
    recursion = 'def descend (n : Nat) : Nat := if h : n = 0 then 0 else descend (n - 1)\n'
    yield 'termination-line', 'certain', recursion + 'termination_by n\ntheorem witness : True := sorry\n'
    yield 'termination-multiline', 'unknown', recursion + 'termination_by\n  n\ntheorem witness : True := sorry\n'
    yield 'termination-placeholder', 'unknown', (
        recursion + 'termination_by if True then n else (sorry : Nat)\ntheorem witness : True := sorry\n')
    yield 'decreasing-line', 'unknown', recursion + 'termination_by n\ndecreasing_by sorry\n'
    yield 'local-instance-named', 'certain', (
        'local instance fixtureInhabited : Inhabited Nat := sorry\ntheorem witness : True := True.intro\n')
    yield 'local-instance-unnamed', 'certain', (
        'local instance : Inhabited Nat := ⟨1⟩\ntheorem witness : True := sorry\n')
    yield 'local-notation', 'unknown', (
        'local notation "myZero" => (0 : Nat)\ntheorem witness : myZero = 0 := rfl\n')
    yield 'stop-explicit-binder', 'certain', (
        'theorem witness (stop : Nat → Prop) : True := sorry\n')
    yield 'stop-implicit-binder', 'certain', (
        'theorem witness {stop : Nat → Prop} : True := sorry\n')
    yield 'stop-in-type', 'unknown', (
        'theorem witness (stop : Nat → Prop) : stop 0 → stop 0 := id\n')
    yield 'stop-in-binder-tactic', 'unknown', (
        'def witness (x : Nat := by stop exact 0) : Nat := x\n')


def go_string(value):
    return json.dumps(value, ensure_ascii=False)


def run_oracle(oracle, paths):
    run = subprocess.run([oracle, *paths], text=True, capture_output=True, check=True)
    return [json.loads(line) for line in run.stdout.splitlines()]


def main():
    oracle = Path(sys.argv[1]).resolve()
    output = Path(sys.argv[2])
    header_cases = {'module-header', 'prelude-header', 'meta-header', 'quoted-import', 'ordinary-message-prefix'}
    cases = [(name, status, body if name in header_cases else 'import Lean\n' + body)
             for name, status, body in fixtures()]
    with tempfile.TemporaryDirectory(prefix='lean-oracle-') as scratch:
        paths = [Path(scratch) / f'Case{index}.lean' for index in range(len(cases))]
        for path, (_, _, text) in zip(paths, cases, strict=True):
            path.write_text(text)
        plain = [path for path, (name, _, _) in zip(paths, cases, strict=True) if name not in header_cases]
        results_by_path = dict(zip(plain, run_oracle(oracle, plain), strict=True))
        # Lean registers module initializers in the process. Give alternate headers a fresh process.
        for path, (name, _, _) in zip(paths, cases, strict=True):
            if name in header_cases:
                result, = run_oracle(oracle, [path])
                results_by_path[path] = result
        results = [results_by_path[path] for path in paths]
    accepted = 0
    with output.open('w') as out:
        print('// Code generated by testdata/lean-oracle/generate.py. DO NOT EDIT.', file=out)
        print('package main\n', file=out)
        print('var leanOracleCases = []leanOracleCase{', file=out)
        for (name, status, text), result in zip(cases, results, strict=True):
            if not result['accepted']:
                print(f'{name}: Lean rejected it: {result["diagnostics"]}', file=sys.stderr)
                if status == 'certain':
                    raise ValueError(f'positive fixture {name} must elaborate')
                continue
            accepted += 1
            decls = [c for c in result['commands'] if c['declaration'] is not None]
            if not decls and status == 'certain' and name not in ('empty', 'nested-check-binder'):
                raise ValueError(f'positive fixture {name} must declare a name')
            print(f'\t{{name: {go_string(name)}, certainty: {go_string(status)}, text: {go_string(text)}, total: {result["total"]},', file=out)
            if any(c['usesSorry'] and c['placeholders'] == 0 for c in decls):
                print('\t\telaboratedSorry: true,', file=out)
            source_commands = [c for c in result['commands']
                               if c['declaration'] is not None or c['syntaxKind'] == 'Lean.Parser.Command.macro']
            if any(
                entry['start'] is not None
                and not any(c['start'] <= entry['start'] < c['end'] for c in source_commands)
                for entry in result['environment']
            ):
                print('\t\texternalDeclaration: true,', file=out)
            if decls:
                print('\t\tdeclarations: []oracleDeclaration{', file=out)
                for command in decls:
                    d = command['declaration']
                    if d['name'] is None and d['kind'] not in ('instance', 'example'):
                        raise ValueError(f'{name}: missing name for {command}')
                    print(f'\t\t\t{{{go_string(d["kind"])}, {go_string(d["name"] or "")}, {command["placeholders"]}}},', file=out)
                print('\t\t},', file=out)
            print('\t},', file=out)
        print('}', file=out)
    print(f'{accepted} accepted, {len(cases) - accepted} rejected', file=sys.stderr)
    if not accepted:
        raise ValueError('Lean accepted no fixture')
    subprocess.run(['gofmt', '-w', output], check=True)


if __name__ == '__main__':
    main()
