/** The `list-parts` census reads tracked production TypeScript under web/src and parts.json.
 *
 *  second-definition refuses a part name outside its files (and a retired name anywhere).
 *  duplicate-definition refuses a name declared in two canonical files; missing-part refuses
 *  missing files or required declarations. outside-the-set resolves raw drawing bindings to
 *  their source modules, including aliases, namespaces, re-exports, require and import().
 *  It also refuses private urgency maps, claim.actor drawings, intrinsic time elements, private
 *  labels-array JSX maps, CappedGroup name="labels", data-header-label definitions and feature
 *  chip-shape props. Canonical labels composition and measurement selectors are not drawings.
 *  In an inventory member held to a part whose drawing names `words` (the status mark), it
 *  refuses that part's words where they reach displayed content outside the part's own subtree.
 *  They are drawn as the text of an element other than an <option>, whose words its native
 *  control draws (`drawn in <span>`), as a component's children (`<Pill>`), or in a component's
 *  prop other than `key`, `aria-*` and `data-*` (`<TruncatedText children>`). The climb from
 *  the words to such a place passes through expressions, transparent fragments and functions,
 *  and on from a `return` to the function it returns from. Fragments do not replace the value
 *  being judged. It draws nothing where it meets a tag, an intrinsic element's attribute or
 *  property other than `children` or `dangerouslySetInnerHTML.__html`, any other statement, or
 *  a component's prop after passing a function, which the component calls (a callback such as
 *  `optionLabel`). An intrinsic element's `children` prop draws text, except on an <option> or
 *  after passing a function or a
 *  property inside that prop. The `__html` of its dangerouslySetInnerHTML draws the words
 *  (`<div dangerouslySetInnerHTML>`), even after passing a function. Both props can be set as
 *  attributes or by a spread of an object written in place; a whole HTML payload is judged by
 *  its `__html` alone. A spread of any other value on an intrinsic element draws its `children`
 *  (except on <option>) and its `dangerouslySetInnerHTML.__html`, before passing a function,
 *  except a prop a later attribute of the element sets, and `children` where the element has
 *  JSX children (whitespace text holding a line break and an empty expression are none: JSX
 *  drops them). A node drawn in several such places has one hit per part. These selections
 *  apply only to the value being captured, never to an argument or method receiver inside a
 *  call producing it: a call producing a spread or a payload is judged as a whole value (its
 *  returns, receiver and arguments), besides the fields its same-file callees return at the
 *  selected path.
 *  Nothing is drawn inside the children of a component that resolves to one of the part's files,
 *  wrappers and render callbacks included. A value carries the words where it calls one of the
 *  part's words sources or a same-file function that returns them, including a call of a
 *  same-file function's result. Both callable readings follow lexical aliases and shorthand
 *  properties, wrappers, the last comma operand, conditional or logical choices, React's
 *  useCallback, and literal array/object fields and spreads, also through finite local aliases
 *  and destructuring. Field selection also reads what a same-file call returns at the selected
 *  path, besides the call itself, and reads `this` inside a method, getter or setter declared
 *  directly in an object literal as that literal; any other `this` stays unresolved. An object
 *  literal is read from its last property back: a data field, a getter's returns or a method
 *  (which carries nothing until called) at the selected key ends the read, and so does a
 *  setter, after which only the getter it pairs with, if that is the nearest earlier
 *  definition of the field, still yields. Callable choices visit each node once per search and
 *  keep each callable declaration once; a callee is read by a search of its own, and one
 *  already being read adds nothing more.
 *  Selected-container choices reuse route-independent field selections and deduplicate candidate
 *  nodes before callers read them. Root holder writes are memoized per symbol; field selection
 *  reads each distinct candidate once against all of its write paths. Holder traversals keep
 *  separate write and handed-call memos, storing and reusing a result only when none of the
 *  symbols whose route checks it depends on is active in the incoming route. Dependencies pass
 *  through cache hits and recomputes. Only equal value nodes or call/argument nodes at the same
 *  exact path coalesce, in first-seen order; distinct field paths and arguments stay separate.
 *  Selection cache entries keep the complete field path and read mode, and reuse requires that
 *  none of their route dependencies is active. A selection or bound-value read that a re-entry
 *  guard cut short (a call whose returns are already being selected, or a callee already being
 *  read) is not cached. Cyclic reads retain their opaque value, while shorter-path re-entry may
 *  still resolve a self-reference. This finite traversal claims no worst-case cost bound.
 *  A selected local arrow is the same callable whether invoked directly or handed to another
 *  call. Array rest selections may reach any source element, retaining later field keys;
 *  object rest keeps the selected key. Literal selectors otherwise keep their field or array
 *  position; unknown selectors may reach any field. Displayed values keep their complete
 *  selected field path, including a selected HTML payload followed by its `__html`. Callable
 *  field reads do not substitute sibling or deeper writes for the selected callable. A whole
 *  displayed field or method receiver carries writes inside that selected value, not its
 *  siblings. A method's receiver is judged separately from its callable field. A same-file
 *  function can be declared, bound to an arrow or function expression, returned by a same-file
 *  call, declared as an object-literal method, or selected through that finite field grammar,
 *  so a method is found through nested fields, choices, a receiver with other writes, a
 *  same-file call's result and `this`. React's useMemo runs its callback. A value also carries
 *  the words where it reads a local name bound to a value that carries them: what it starts
 *  with, what an assignment or a useState setter writes,
 *  or what is written inside its object by an assignment or Object.assign, also through another
 *  name holding that object or a field of it. A write through a holder reaches the value only
 *  inside the field holding it. Contributing expressions carry words outside blocks, JSX,
 *  functions and verdicts. Object-literal getters carry what they return when the whole object
 *  is displayed, and `this` of an object-literal method or accessor carries what its object
 *  does. A comma contributes only its last operand, and an element-access index selects a value
 *  but is not itself displayed. A function, written in place, named, made with useCallback or
 *  declared as an object-literal method, carries nothing until it is called; setters carry
 *  nothing either, so parameter defaults are not displayed words. A callback handed to a prop
 *  draws nothing. A comparison, `in`, `instanceof`, `!`, `typeof`, `void` or `delete` never
 *  returns the words it evaluates. These resolved non-rendering computations are not drawings
 *  merely because they mention vocabulary. Where the words may reach a drawing through a call
 *  it does not read, it refuses the drawing as an unread transfer and names the call
 *  (`may reach <span> through an unread call of useWords`):
 *  a call, followed or not, that is handed a words-source function or a function of its file
 *  whose returns carry the words (judged as any value is, JSX left to where it draws), since no
 *  parameter is bound to its argument. Finite argument spreads select the tuple's entries and
 *  apply the same transfer policy as ordinary arguments;
 *  an uncalled formatter reference is still no rendered text. It also refuses a call handed
 *  the drawn local name or an overlapping field as an argument (also inside an object or array
 *  literal) or as the receiver of a method, beside another argument that carries the words,
 *  where the root name's values are not all primitive literals and the call is neither React's
 *  nor Object.assign with the name as its target. A currently plain selected field does not
 *  erase this unread transfer into its mutable root, including inside a displayed composite,
 *  a projected inline literal, a call argument, a method receiver or the return of a displayed
 *  same-file call (including useMemo's callback). These drawing-only returns are memoized apart
 *  from ordinary bound-value snapshots. A copied primitive, including an earlier call result,
 *  still has no mutable-root fallback.
 *  A call of a function from the same call result as a local value is also an unread
 *  transfer into that value when an argument carries the words. The result is the call a
 *  variable starts with, reached from the value's own variable, or its pattern's, through each
 *  variable that starts with a name or a field read off one (`const shown = box.value`). A name
 *  holding part of that result counts: one its pattern binds at any depth, and one holding a
 *  part of such a name through an alias, a destructuring or a field read (`const {set} = box`).
 *  So do a call of such a name (`send(…)`) and a call of a method read off one, also through
 *  `!`, `as` and nested members (`box!.set(…)`, `box.api.set(…)`, `box[key](…)`); two calls are
 *  two results. These transfers are read whenever the value is read, including through an
 *  alias; a useReducer dispatch or a custom hook's updater counts whatever the hook is named.
 *  React's useState setter keeps its precise reading as a write of the argument's value, and
 *  proven words win over an unread transfer. It does not follow a function of another file, so
 *  words such a function returns are out of its view unless they reach a drawing in the
 *  member's own code; nor does it see a setter handed to another component, an imperative write
 *  to a DOM node, or a write through `this` or a call handed `this` that may change it: it
 *  resolves `this` only to read its object.
 *  It is no complete analysis of JavaScript.
 *  view-draws-frame refuses intrinsic overflow-auto/overflow-y-auto and ViewportAnchor in a
 *  view; view-draws-control refuses non-checkbox inputs, selects and picker/menu roles;
 *  view-draws-age-words refuses formatter calls in a view, even from the canonical age part.
 *  view-misses-part and member-misses-part refuse missing expected imports; stale-member refuses
 *  an absent inventory file. stale-exception refuses any changed, absent or ambiguous exact AST
 *  element/token. marker-outside-part refuses JSX and object-literal part/form definitions
 *  outside their owner; spreading an object built by a canonical part is allowed.
 *
 *  A view reaches a part only through its own files, components/** and other views' files.
 *  A member also reaches a part through inventory members held to that same part, never through
 *  an arbitrary feature helper or a member held only to other parts. Each chain witnesses that reach.
 *  It witnesses no more: a member that takes a part through such a delegate is refused its own
 *  drawing of the part as any other file is.
 *  A copy under a new name, outside every view, with none of a part's private signals (for
 *  example a hand-written <span>P1</span>) is invisible to this census. The inventory names
 *  today's such drawings; the clone gate refuses a copy of 50 tokens and 5 lines.
 *  Helpers in ../list-parts own table validation, binding/value analysis and rule families. */

import { readFileSync } from "node:fs";
import { join } from "node:path";
import ts from "typescript";
import type { CensusGroup, CensusHit } from "../census";
import { git } from "../git";
import { definitionRules } from "../list-parts/definitions";
import { drawingRules } from "../list-parts/drawing-rules";
import { moduleIdentity, moduleKey } from "../list-parts/module-identity";
import { rawBindingRules } from "../list-parts/raw-bindings";
import { importReachability } from "../list-parts/reachability";
import { type Fault, type FaultSink, reportFaults } from "../list-parts/reporting";
import { statusWordRules } from "../list-parts/status-words";
import { walk } from "../list-parts/syntax";
import { production, sourceRoot, tableOf, tablePath } from "../list-parts/table";
import { valueAnalysis } from "../list-parts/value-analysis";

const group: CensusGroup = {
  name: "list-parts",
  async run(root) {
    const tracked = (await git(["ls-files", "-z", "--", sourceRoot], root))
      .split("\0")
      .filter(Boolean)
      .map((file) => file.slice(sourceRoot.length));
    if (!tracked.includes(tablePath)) throw new Error(`${tablePath}: missing table`);
    const table = tableOf(readFileSync(join(root, sourceRoot, tablePath), "utf8"));
    const sources = new Map<string, ts.SourceFile>();
    for (const file of tracked.filter(production).sort())
      sources.set(
        file,
        ts.createSourceFile(
          file,
          readFileSync(join(root, sourceRoot, file), "utf8"),
          ts.ScriptTarget.Latest,
          true,
          file.endsWith("x") ? ts.ScriptKind.TSX : ts.ScriptKind.TS
        )
      );
    const owner = new Map(
      table.parts.flatMap((part) => part.files.map((file) => [moduleKey(file), part.part] as const))
    );
    const identity = moduleIdentity({ sources, canonical: new Set(owner.keys()) });
    const values = valueAnalysis(identity);
    const reachability = importReachability({ table, sources, owner });
    const hits: CensusHit[] = [];
    const faults: Fault[] = [];
    const add: FaultSink = (fault) => {
      faults.push(fault);
    };
    const definitions = definitionRules({ parts: table.parts, add });
    const words = statusWordRules({
      parts: table.parts,
      memberParts: reachability.memberParts,
      owner,
      origin: identity.origin,
      values,
      add,
    });
    const rawBindings = rawBindingRules({
      parts: table.parts,
      owner,
      origin: identity.origin,
      add,
    });
    const drawings = drawingRules({ parts: table.parts, owner, origin: identity.origin, add });
    for (const [file, source] of sources) {
      const wordRule = words.forFile(file);
      const rawRule = rawBindings.forFile(file);
      const drawingRule = drawings.forFile({ file, isView: reachability.allViewFiles.has(file) });
      walk(source, (node) => {
        definitions.visit(file, node);
        wordRule(node);
        rawRule(node);
        drawingRule(node);
      });
    }
    const defined = definitions.report({ sources, hits });
    const imports = reachability.report(hits);
    const used = reportFaults({ faults, exceptions: table.exceptions, sources, hits });
    return {
      filesRead: sources.size,
      hits,
      counts: {
        "list parts defined": defined,
        "view imports": imports,
        "inventory members": table.inventory.length,
        "exceptions used": used,
      },
    };
  },
};
export default group;
