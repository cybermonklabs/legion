/** The `list-parts` census reads tracked production TypeScript under web/src and parts.json.
 *
 *  second-definition refuses a part name outside its files (and a retired name anywhere).
 *  duplicate-definition refuses a name declared in two canonical files; missing-part refuses
 *  missing files or required declarations. outside-the-set resolves raw drawing bindings to
 *  their source modules, including aliases, namespaces, re-exports, require and import(). It
 *  reads a name by its lexical binding, not its spelling: a `require(...)` loads a module, for a
 *  binding it resolves and for the imports by which a view or member reaches a part alike, only
 *  where `require` has no declaration outside a declaration file and `declare`, so a call of a
 *  function, variable, parameter or import of the file named `require` loads none; the local
 *  name of an `export {name}` that names no module stands for the local it exports; and a
 *  variable a module outside the parts exports itself stands for what its declaration holds.
 *  It also refuses private urgency maps, claim.actor drawings, intrinsic time elements, private
 *  labels-array JSX maps, CappedGroup name="labels", data-header-label definitions and feature
 *  chip-shape props. Canonical labels composition and measurement selectors are not drawings.
 *  In an inventory member held to a part whose drawing names `words` (the status mark), each
 *  source of that part's words must stand in an accepted position. A source is a reference,
 *  outside imports, type queries (`typeof name.field` and a query's type arguments included) and
 *  the names declarations give, that resolves to one of the words' functions, by its own binding
 *  or through the fixed-name chain below: each call of one, and each such function not called.
 *  The local name of an `export {name}` that names no module is such a reference where the local
 *  it exports resolves to one. A field read off a source is that source, not a second one. Every
 *  other source is one outside-the-set hit on its own line. A call of a source is judged where
 *  its value stands, a source not called where the reference stands, each up to parentheses. The
 *  accepted positions, and why each hands no words on:
 *  1. the whole value or child of an element of the part's mark: the mark's element is a module
 *     of the part, and its values are the mark's wherever it hands them on;
 *  2. a whole child of an <option>: its native control draws the text;
 *  3. the whole value of an intrinsic element's attribute other than `children` and
 *     `dangerouslySetInnerHTML`, for a call also as a piece of a template or concatenation that
 *     is that value: an intrinsic element runs no code of the file and draws no other attribute
 *     as text;
 *  4. the whole child or prop of an element inside the mark's subtree (an element of the mark,
 *     or one inside the children of one, through functions and statements, so a render callback
 *     of the mark is the mark's) that is intrinsic, or of an imported component and handed no
 *     value that could be a function of the file (no spread, and every other prop but `key` and
 *     every child a literal, a template, an arithmetic or comparison result, JSX, a words call
 *     or a `const` name holding one): the drawing is inside the subtree the mark owns, and
 *     across the module boundary the component can hand a value back only to a function handed
 *     at that element, of which there is none;
 *  5. for a function not called, the whole value of a prop of an imported component at which
 *     every other prop and every child (text is a literal) is a value the rule resolves locally:
 *     a primitive literal, a template whose parts are such values, the result of an arithmetic
 *     operator, a comparison, `in` or `instanceof`, a words call, or a `const` name holding one.
 *     It is the component's choice-label callback. Such values hold no function and no object,
 *     so across the module boundary the component can call the callback and draw its label but
 *     holds no function or object of the file to hand either back to. A spread, a function,
 *     JSX, a call result, a field read or any other value at that element could carry one, so
 *     there the callback is a hit; an element whose other props are read by hand and carry none
 *     back takes an exact exception, with its reason;
 *  6. the whole initializer of a `const` simple name that the file does not export (by an
 *     `export` on its statement, `export {name}` or `export default name`), every reference of
 *     which stands in an accepted position, recursively. References in TypeScript type queries
 *     are ignored because they consume no runtime value. A `const` cannot be written again, so
 *     its value reaches only where its references stand, and an exported const is read by
 *     modules this rule does not read;
 *  7. a direct operand of `==`, `===`, `!=` or `!==`: the result is a boolean;
 *  8. a direct operand of `<`, `<=`, `>` or `>=`: the result is a boolean;
 *  9. a direct operand of `in`: the result is a boolean;
 *  10. a direct operand of `instanceof`: the result is a boolean;
 *  11. the operand of `!`: the result is a boolean;
 *  12. the operand of `typeof`: the result is the name of a type;
 *  13. the operand of `void`: the result is undefined;
 *  14. a whole expression statement: the result is discarded.
 *  A call of a source stands accepted in positions 1-4 and 6-14, a source not called in 3-14.
 *  Positions 1, 4 and 5 hold only for a tag whose binding passes through no `let` or `var`,
 *  nor a binding element of one: such a name can be written again, so its element may draw
 *  something else.
 *  In 4 and 5 the name `undefined` is a literal only where it resolves to no declaration, as the
 *  global does: a binding of the file named `undefined` is read as any other name.
 *  A hit names where its source stands. From the source the climb passes parentheses, `as`,
 *  `satisfies` and non-null, template and concatenation pieces, conditional and logical
 *  branches, transparent fragments, and the elements, spreads and property values of object and
 *  array literals; it goes on from a callee to the value of its call, and from the whole
 *  initializer of a `const` to the first of its references that is not accepted. It names the
 *  first other parent: a child of an element, or a prop or spread of an intrinsic element, is
 *  `drawn in <tag>` (`<tag dangerouslySetInnerHTML>` for that prop); a prop or spread of a
 *  component is `through an unread render of <Name>`; an argument of a call, `new` or tagged
 *  template, or the receiver of a called method, is `through an unread call of <callee>`; any
 *  other place is `in <the place> at <file>:<line>`: an assignment, a return, a `let`
 *  initializer, an export, a literal a name holds (`in a literal in the initializer of box`),
 *  an exported `const` whose references are all accepted (`in the exported const todoWord`),
 *  and so on.
 *  The fixed-name chain is followed in every inventory member held to the status part, inside a
 *  declared view or not. It is a chain of identifiers, fixed property names and string-literal
 *  keys that the lexical resolver follows through imports, exports, barrels, namespaces, default
 *  exports and `const` aliases, including namespaces held in fixed fields and fixed-key `const`
 *  object destructuring (renamed and nested bindings included). It selects properties of `const`
 *  object literals at any depth (a method, an arrow, a function, a shorthand property or a named
 *  initializer) and static class members. The last fixed key of an object literal wins. A static
 *  field wins over a static method of the same name wherever either is written, since fields
 *  initialize after methods. A later explicit fixed member fixes a name after an unread spread or
 *  computed member. Where the chain holds one of the words' functions itself (a `const` alias, or
 *  a field of an exported `const` object or a static member of an exported class that names it),
 *  the reference at its end is a source as the function's own reference is, judged where it
 *  stands. A field read off a binding that a part's own module exports stays that module's
 *  binding, as an import does. A call that only the chain resolves (through a field or a static
 *  member, for example) is not thereby a words call for positions 4 and 5.
 *  In a declared view's inventory members held to the status part, a helper is also a source
 *  where its selected written body uses status words outside the accepted positions above,
 *  even if it returns plain text. This includes entry and member files, but not view files
 *  outside that inventory. A helper is a function the source writes and fixes by name through
 *  the same chain, which for a helper ends at a function declaration, function expression, arrow
 *  or method, async and generator functions included. In the bodies selected for these files, a
 *  reference through which the chain holds one of the words' functions is a source too.
 *  Rendered imported JSX components can also be helper sources: their selected bodies are read
 *  by the same rule, and their tag references use the same accepted positions.
 *  A body in a declared-view inventory member held to this part is judged by that file's own
 *  source walk, not expanded again at callers. Inventory membership outside declared views
 *  does not stop expansion.
 *  Only helper bodies outside the part's own files are selected. Nested written bodies are read,
 *  accessors among them, except class declarations and class expressions. Further lexical helper
 *  calls select their own bodies. Member selection does not read unselected siblings. A `yield`
 *  or an `await` of a source is no accepted position. A recursive route stops at a repeated
 *  function or name. No call arguments or parameters are substituted, and no returns, writes,
 *  state or instances are interpreted.
 *  The own-member selector does not follow implicit prototype lookup or inherited static members.
 *  The resolver selects no callee that exists only when the code runs, and these stay limits:
 *  instance members reached through `new`; getters and setters, which are accessors and select
 *  no callee; computed keys other than string or number literals, and members that an unread
 *  object spread or computed member written after them can replace; static members that a static
 *  block can replace; rest or default destructuring bindings; calls through `call`, `apply` or
 *  `bind`; `Reflect`; `Proxy`; argument-passed values; and values written after declaration, as a
 *  `let` or `var` container can be. Default bindings require conditional selection. Rest bindings
 *  and object spreads copy properties. These operations are not fixed-name chains.
 *  Spread values and runtime initialization are not read.
 *  Each helper reference uses the same positions above. Its call is not thereby a known scalar
 *  for positions 4 and 5: its body could return a function or object.
 *  A member outside declared views reads no helper's body: there a call of another module's
 *  wrapper (a function that calls a words function and hands on its result) is no source, and
 *  that stays a documented limit.
 *  Otherwise each source is judged where it stands, without following parameters, runs, writes,
 *  state, instances or fields the chain does not fix. A value outside the accepted positions is a
 *  hit even where it would never be drawn (a field beside the field drawn, an argument of a
 *  function that drops it).
 *  A hit names the source's position, not a later drawing. A words function read at a key the
 *  resolver cannot name (`model[key]`) is invisible. This is no complete analysis of JavaScript.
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
 *  Helpers in ../list-parts own table validation, binding analysis and rule families. */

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
    const reachability = importReachability({ table, sources, owner, checker: identity.checker });
    const hits: CensusHit[] = [];
    const faults: Fault[] = [];
    const add: FaultSink = (fault) => {
      faults.push(fault);
    };
    const definitions = definitionRules({ parts: table.parts, add });
    const words = statusWordRules({
      parts: table.parts,
      memberParts: reachability.memberParts,
      allViewFiles: reachability.allViewFiles,
      owner,
      origin: identity.origin,
      reaches: identity.reaches,
      functionOf: identity.functionOf,
      checker: identity.checker,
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
