/**
 * The composer census (INFRA-1503) held to the draft matrix: every item the census finds, of
 * every mount of a draft field (`MentionComposer`, the ask card's answer field and
 * `AskReplyComposer`), has an entry in a draft matrix file's coverage list, a row of that file or
 * one of its numbered reasons; every entry names an item the census still finds; a row names a
 * test of its file; and a reason has words. So a host that adds a conditional above its field, a
 * new mount, or a new form of the layout fails here until a matrix file answers for it. The
 * census fails closed: a mount it cannot place, or an element, a helper or a slot between a mount
 * and the routes it cannot read, fails here too, by where it is.
 *
 * The census reads the `web/src` this file is in, or the copy of it `COMPOSER_CENSUS_ROOT`
 * names, so that a change planted in a scratch copy is censused with this test unchanged. The
 * coverage lists and the matrix files' titles are always this tree's.
 */
import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { coverage as signIn } from "../../draft-matrix.sign-in.coverage";
import { coverage as agentsRow } from "../../features/agents/draft-matrix.agents-row.coverage";
import { coverage as docked } from "../../features/conversation/draft-matrix.docked.coverage";
import { coverage as edit } from "../../features/conversation/draft-matrix.edit.coverage";
import { coverage as inlineReply } from "../../features/conversation/draft-matrix.inline-reply.coverage";
import { coverage as issuePage } from "../../features/conversation/draft-matrix.issue-page.coverage";
import { coverage as issuePageOutline } from "../../features/conversation/draft-matrix.issue-page-outline.coverage";
import { coverage as phoneThread } from "../../features/conversation/draft-matrix.phone-thread.coverage";
import { coverage as dashboardThreadItem } from "../../features/dashboard/draft-matrix.thread-item.coverage";
import { coverage as ask } from "../../features/inbox/draft-matrix.ask.coverage";
import { coverage as messageBox } from "../../features/inbox/draft-matrix.message-box.coverage";
import { coverage as threadBox } from "../../features/inbox/draft-matrix.thread-box.coverage";
import { coverage as threads } from "../../features/issue-page/threads/draft-matrix.threads.coverage";
import { coverage as margin } from "../../features/margin/draft-matrix.margin.coverage";
import { type CensusItem, composerCensus, keyParts } from "./census";
import type { CoverageEntry } from "./coverage";
import { readProgram } from "./program";
import { testTitles } from "./test-titles";
import { walkUp } from "./walk";

const WEB_SRC = join(import.meta.dir, "..", "..");

/** The draft matrix files, under `web/src`, with their coverage lists. */
const MATRIX: readonly { readonly file: string; readonly entries: readonly CoverageEntry[] }[] = [
  { entries: signIn, file: "draft-matrix.sign-in.test.tsx" },
  { entries: agentsRow, file: "features/agents/draft-matrix.agents-row.test.tsx" },
  { entries: docked, file: "features/conversation/draft-matrix.docked.test.tsx" },
  { entries: edit, file: "features/conversation/draft-matrix.edit.test.tsx" },
  { entries: inlineReply, file: "features/conversation/draft-matrix.inline-reply.test.tsx" },
  { entries: issuePage, file: "features/conversation/draft-matrix.issue-page.test.tsx" },
  {
    entries: issuePageOutline,
    file: "features/conversation/draft-matrix.issue-page-outline.test.tsx",
  },
  { entries: phoneThread, file: "features/conversation/draft-matrix.phone-thread.test.tsx" },
  { entries: dashboardThreadItem, file: "features/dashboard/draft-matrix.thread-item.test.tsx" },
  { entries: ask, file: "features/inbox/draft-matrix.ask.test.tsx" },
  { entries: messageBox, file: "features/inbox/draft-matrix.message-box.test.tsx" },
  { entries: threadBox, file: "features/inbox/draft-matrix.thread-box.test.tsx" },
  { entries: margin, file: "features/margin/draft-matrix.margin.test.tsx" },
  { entries: threads, file: "features/issue-page/threads/draft-matrix.threads.test.tsx" },
];

const { items, unread } = composerCensus(process.env.COMPOSER_CENSUS_ROOT ?? WEB_SRC);
const byKey = new Map(items.map((item) => [item.key, item]));

const listOf = (file: string) => file.replace(/\.test\.tsx$/, ".coverage.ts");

/** An item as a failure names it: its host, the mount or component it is about, its kind and
 *  expression, and where it is. */
function named(item: CensusItem): string {
  const detail = item.detail === "" ? "" : `; ${item.detail}`;
  return `${item.host} · ${item.mount} · ${item.kind} · ${item.expression} (${item.at.join(", ")}${detail})`;
}

/** The matrix files an item belongs in. A file answers for a mount where it answers for that
 *  mount's lifetime, and for a place (a host's code, about one component) where it answers for an
 *  item there. So: the files answering at the same place above one of the same mounts that also
 *  answer for one of those mounts; else any file answering at the same place above one of the
 *  same mounts, as the issue page's file does above the Conversation's; else at the same place;
 *  else for one of the mounts. */
function homesOf(item: CensusItem): string[] {
  const filesWhere = (rule: (other: CensusItem) => boolean) =>
    MATRIX.filter(({ entries }) =>
      entries.some((entry) => {
        const other = byKey.get(entry.key);
        return other !== undefined && rule(other);
      })
    ).map(({ file }) => file);
  const samePlace = (other: CensusItem) => other.host === item.host && other.mount === item.mount;
  const sameMount = (other: CensusItem) => other.above.some((name) => item.above.includes(name));
  const placed = filesWhere((other) => samePlace(other) && sameMount(other));
  const owners = filesWhere((other) => other.kind === "lifetime" && sameMount(other));
  const both = placed.filter((file) => owners.includes(file));
  return [both, placed, filesWhere(samePlace), owners].find((files) => files.length > 0) ?? [];
}

/** An entry's item as a failure names it, read back from its key. */
function entryNamed(entry: CoverageEntry): string {
  const { expression, host, kind, mount } = keyParts(entry.key);
  return `${host} · ${mount} · ${kind} · ${expression}`;
}

test("the composer census places every mount and reads everything between a mount and the routes", () => {
  expect(unread).toEqual([]);
});

test("every item the composer census finds has a draft matrix row or a numbered reason", () => {
  const answered = new Set(MATRIX.flatMap(({ entries }) => entries.map((entry) => entry.key)));
  const missing = items
    .filter((item) => !answered.has(item.key))
    .map((item) => {
      const homes = homesOf(item).map(listOf);
      return homes.length > 0
        ? `${named(item)} has no row and no reason; it belongs in ${homes.join(" or ")}`
        : `${named(item)} has no row and no reason, and no matrix file answers for ${item.above.join(", ")}: it belongs in a draft matrix file of its own`;
    });
  expect(missing).toEqual([]);
});

test("every coverage entry names an item the composer census still finds", () => {
  const stale = MATRIX.flatMap(({ entries, file }) =>
    entries
      .filter((entry) => !byKey.has(entry.key))
      .map((entry) => `${listOf(file)}: ${entryNamed(entry)} is no item of the census`)
  );
  expect([...new Set(stale)]).toEqual([]);
});

test("every row entry names a test of its draft matrix file", () => {
  const wrong: string[] = [];
  for (const { entries, file } of MATRIX) {
    const { titles, unread } = testTitles(join(WEB_SRC, file));
    for (const line of unread) wrong.push(`${file}, ${line}`);
    for (const entry of entries) {
      if (!("row" in entry) || titles.has(entry.row)) continue;
      wrong.push(
        `${listOf(file)}: "${entry.row}", for ${entryNamed(entry)}, is no test of ${file}`
      );
    }
  }
  expect(wrong).toEqual([]);
});

test("every reason entry has words", () => {
  const empty = MATRIX.flatMap(({ entries, file }) =>
    entries
      .filter((entry) => "reason" in entry && !/\p{L}{2,}/u.test(entry.reason))
      .map((entry) => `${listOf(file)}: the reason for ${entryNamed(entry)} has no words`)
  );
  expect(empty).toEqual([]);
});

const directory = temporaryDirectories("composer-census-walk-");

/** A walk from the fixture's one field in Host, through the same parser and index as the app. */
function fixtureWalk(source: string) {
  const root = directory();
  writeFileSync(join(root, "example.tsx"), source);
  const program = readProgram(root);
  const host = program.comps.get("example.tsx#Host");
  const field = program.usesById.get("example.tsx#Field")?.[0]?.element;
  if (host === undefined || field === undefined) {
    throw new Error("the fixture needs Host and Field");
  }
  return walkUp(program, field, host);
}

test("a slot handed to a called function prop is drawn where the caller's parameter is drawn", () => {
  const walked = fixtureWalk(`
    function Field() { return <input />; }
    function Frame(props) { return <aside>{props.body(props.lines)}</aside>; }
    function Host(props) {
      return <Frame lines={<Field />} body={(lines) =>
        props.open ? <section>{lines}</section> : <div>{lines}</div>
      } />;
    }
  `);
  expect(walked.unread).toEqual([]);
  expect(
    walked.items
      .filter((item) => item.kind === "conditional")
      .map((item) => [item.unit.name, item.expression, item.inside])
  ).toEqual([
    ["Host", "(props.open) ? …", false],
    ["Host", "!(props.open) ? …", false],
  ]);
  expect(
    walked.items.filter((item) => item.kind === "element").map((item) => item.expression)
  ).toEqual(["<section>", "<div>", "<aside>"]);
});

test("a called destructured function prop follows its argument, not a shadowed parameter", () => {
  const walked = fixtureWalk(`
    function Field() { return <input />; }
    function Frame({ lines, body }) { return <aside>{body("label", lines)}</aside>; }
    function Host() {
      return <Frame lines={<Field />} body={(_, lines) => {
        const other = (lines) => <Missing>{lines}</Missing>;
        return <main>{lines}</main>;
      }} />;
    }
  `);
  expect(walked.unread).toEqual([]);
  expect(
    walked.items.filter((item) => item.kind === "element").map((item) => item.expression)
  ).toEqual(["<main>", "<aside>"]);
});

for (const body of ["body={() => <div />}", "body={unread}", ""]) {
  test(`a called function prop whose parameter's drawing is unread fails closed: ${body || "omitted"}`, () => {
    const walked = fixtureWalk(`
      function Field() { return <input />; }
      function Frame(props) { return <aside>{props.body(props.lines)}</aside>; }
      function Host() { return <Frame lines={<Field />} ${body} />; }
    `);
    expect(walked.unread).toHaveLength(1);
    expect(walked.unread[0]).toContain("so what props.body(…) draws is unread");
  });
}

for (const [anchor, readable] of [
  ['{{ className: "rows" }}', true],
  ["{unknown}", false],
  ["{{ ...unknown }}", false],
  ["{{ as: Other }}", false],
] as const) {
  test(`a dynamic plain tag rejects only spreads that may pass its tag prop: ${anchor}`, () => {
    const walked = fixtureWalk(`
      function Field() { return <input />; }
      function Anchor({ as: Tag = "div", children }) { return <Tag>{children}</Tag>; }
      function Frame(props) { return <Anchor {...props.anchor}>{props.lines}</Anchor>; }
      function Host() { return <Frame anchor=${anchor} lines={<Field />} />; }
    `);
    expect(walked.unread).toHaveLength(readable ? 0 : 1);
    if (!readable) expect(walked.unread[0]).toContain("<Tag> is no component");
  });
}

test("passed constants decide a receiver's branches without stopping its walk", () => {
  const walked = fixtureWalk(`
    function Field() { return <input />; }
    function Frame(props) {
      const { box } = props;
      if (props.closed) return null;
      return box.element === "section"
        ? <section hidden={props.hidden} key={props.id}>{props.lines}</section>
        : <div>{props.lines}</div>;
    }
    function Host() {
      return <Frame box={{ element: "section" }} closed={false} hidden={false} lines={<Field />} />;
    }
  `);
  expect(walked.unread).toEqual([]);
  expect(
    walked.items.filter((item) => item.kind === "conditional" || item.kind === "early return")
  ).toEqual([]);
  expect(walked.items.filter((item) => item.kind === "key").map((item) => item.expression)).toEqual(
    ["<section key={props.id}>"]
  );
  expect(walked.items.some((item) => item.expression === "<section>")).toBe(true);
});

for (const expression of [
  "props.enabled && props.lines",
  "props.disabled || props.lines",
  "props.fallback ?? props.lines",
]) {
  test(`passed constants decide a receiver's short-circuit branch: ${expression}`, () => {
    const walked = fixtureWalk(`
      function Field() { return <input />; }
      function Frame(props) { return <main>{${expression}}</main>; }
      function Host() { return <Frame enabled disabled={false} lines={<Field />} />; }
    `);
    expect(walked.unread).toEqual([]);
    expect(walked.items.filter((item) => item.kind === "conditional")).toEqual([]);
    expect(walked.items.some((item) => item.expression === "<main>")).toBe(true);
  });
}

test("a second drawing of the same receiver keeps the branches its caller does not decide", () => {
  const walked = fixtureWalk(`
    function Field() { return <input />; }
    function Frame(props) {
      return props.enabled ? <section>{props.lines}</section> : <div>{props.lines}</div>;
    }
    function Host(props) {
      const lines = <Field />;
      return <><Frame enabled lines={lines} /><Frame enabled={props.enabled} lines={lines} /></>;
    }
  `);
  expect(walked.unread).toEqual([]);
  expect(
    walked.items.filter((item) => item.kind === "conditional").map((item) => item.expression)
  ).toEqual(["(props.enabled) ? …", "!(props.enabled) ? …"]);
});

test("a dynamic tag's spread remains unread when a caller sits outside indexed components", () => {
  const walked = fixtureWalk(`
    function Field() { return <input />; }
    function Anchor({ as: Tag = "div", children }) { return <Tag>{children}</Tag>; }
    function Frame(props) { return <Anchor {...props.anchor}>{props.lines}</Anchor>; }
    const root = <Frame anchor={unknown} />;
    function Host() { return <Frame anchor={{ className: "rows" }} lines={<Field />} />; }
  `);
  expect(walked.unread).toHaveLength(1);
  expect(walked.unread[0]).toContain("<Tag> is no component");
});

test("wrapped children override a children attribute when deciding receiver branches", () => {
  const walked = fixtureWalk(`
    function Field() { return <input />; }
    function Frame(props) {
      return props.children === undefined ? <section>{props.children}</section> : <div>{props.children}</div>;
    }
    function Host() { return <Frame children={undefined}><Field /></Frame>; }
  `);
  expect(walked.unread).toEqual([]);
  expect(
    walked.items.filter((item) => item.kind === "conditional").map((item) => item.expression)
  ).toEqual(["(props.children === undefined) ? …", "!(props.children === undefined) ? …"]);
});

for (const fixture of [
  {
    name: "receiver props mutation",
    receiver: "props.enabled = globalThis.liveEnabled;",
    host: "",
    passed: "enabled",
    condition: "props.enabled",
  },
  {
    name: "const local object mutation",
    receiver: "",
    host: "const options = { enabled: true }; options.enabled = globalThis.liveEnabled;",
    passed: "options={options}",
    condition: "props.options.enabled",
  },
  {
    name: "const local object mutation through an alias",
    receiver: "",
    host: "const options = { enabled: true }; const alias = options; alias.enabled = globalThis.liveEnabled;",
    passed: "options={options}",
    condition: "props.options.enabled",
  },
  {
    name: "Object.assign changes a local object's field",
    receiver: "",
    host: "const options = { enabled: true }; Object.assign(options, { enabled: globalThis.liveEnabled });",
    passed: "options={options}",
    condition: "props.options.enabled",
  },
]) {
  test(`constant pruning retains branches after ${fixture.name}`, () => {
    const walked = fixtureWalk(`
      function Field() { return <input />; }
      function Frame(props) {
        ${fixture.receiver}
        return ${fixture.condition} ? <section>{props.lines}</section> : <div>{props.lines}</div>;
      }
      function Host() {
        ${fixture.host}
        return <Frame ${fixture.passed} lines={<Field />} />;
      }
    `);
    expect(walked.unread).toEqual([]);
    expect(
      walked.items.filter((item) => item.kind === "conditional").map((item) => item.expression)
    ).toEqual([`(${fixture.condition}) ? …`, `!(${fixture.condition}) ? …`]);
  });
}

test("a reassigned render callback retains both wrappers and their boundary or reports its drawing unread", () => {
  const walked = fixtureWalk(`
    function Field() { return <input />; }
    function Frame(props) { return <aside>{props.body(props.lines)}</aside>; }
    function Host(props) {
      let body = (lines) => <main>{lines}</main>;
      if (props.open) body = (lines) => <section>{lines}</section>;
      return <Frame lines={<Field />} body={body} />;
    }
  `);
  if (walked.unread.length > 0) {
    expect(walked.unread).toEqual([expect.stringContaining("props.body(…)")]);
  } else {
    expect(
      walked.items.filter((item) => item.kind === "element").map((item) => item.expression)
    ).toEqual(expect.arrayContaining(["<main>", "<section>", "<aside>"]));
    expect(
      walked.items
        .filter((item) => item.kind === "conditional" || item.kind === "early return")
        .map((item) => item.expression)
    ).toEqual(expect.arrayContaining([expect.stringContaining("props.open")]));
  }
});

// The receiver is passed a scalar, so no element is handed the object a call changes.
for (const fixture of [
  {
    name: "Object.assign changes a local object whose field is passed as a scalar",
    host: "const options = { enabled: true }; Object.assign(options, { enabled: globalThis.liveEnabled });",
  },
  {
    name: "a for-of variable hands a local object to Object.assign",
    host: "const options = { enabled: true }; for (const o of [options]) Object.assign(o, { enabled: globalThis.liveEnabled });",
  },
  {
    name: "a parameter default hands a local object to Object.assign",
    host: "const options = { enabled: true }; const mutate = (o = options) => Object.assign(o, { enabled: globalThis.liveEnabled }); mutate();",
  },
]) {
  test(`constant pruning retains branches after ${fixture.name}`, () => {
    const walked = fixtureWalk(`
      function Field() { return <input />; }
      function Frame(props) {
        return props.enabled ? <section>{props.lines}</section> : <div>{props.lines}</div>;
      }
      function Host() {
        ${fixture.host}
        return <Frame enabled={options.enabled} lines={<Field />} />;
      }
    `);
    expect(walked.unread).toEqual([]);
    expect(
      walked.items.filter((item) => item.kind === "conditional").map((item) => item.expression)
    ).toEqual(["(props.enabled) ? …", "!(props.enabled) ? …"]);
  });
}

for (const mutation of ["Object.assign(cfg[k], { on: globalThis.liveOn });", "mutate(cfg[k]);"]) {
  test(`constant pruning retains branches after a computed key hands on a local object: ${mutation}`, () => {
    const walked = fixtureWalk(`
      function Field() { return <input />; }
      function Frame(props) {
        const cfg = { a: { on: true } };
        const k = "a";
        ${mutation}
        return props.show && cfg.a.on ? <section>{props.lines}</section> : <div>{props.lines}</div>;
      }
      function Host() { return <Frame show lines={<Field />} />; }
    `);
    expect(walked.unread).toEqual([]);
    expect(
      walked.items.filter((item) => item.kind === "conditional").map((item) => item.expression)
    ).toEqual(["(props.show && cfg.a.on) ? …", "!(props.show && cfg.a.on) ? …"]);
  });
}

for (const [name, components] of [
  [
    "a reassigned function declaration handed as a render callback",
    `function Frame(props) { return <aside>{props.body(props.lines)}</aside>; }
    function Host(props) {
      function body(lines) { return <main>{lines}</main>; }
      if (props.open) body = (lines) => <section>{lines}</section>;
      return <Frame lines={<Field />} body={body} />;
    }`,
  ],
  [
    "a reassigned helper the field is handed to",
    `function Host(props) {
      let page = (lines) => <main>{lines}</main>;
      if (props.open) page = (lines) => <section>{lines}</section>;
      return <aside>{page(<Field />)}</aside>;
    }`,
  ],
] as const) {
  test(`${name} retains both drawings and their boundary or reports its drawing unread`, () => {
    const walked = fixtureWalk(`
      function Field() { return <input />; }
      ${components}
    `);
    if (walked.unread.length > 0) {
      expect(walked.unread).toHaveLength(1);
    } else {
      expect(
        walked.items.filter((item) => item.kind === "element").map((item) => item.expression)
      ).toEqual(expect.arrayContaining(["<main>", "<section>"]));
      expect(
        walked.items
          .filter((item) => item.kind === "conditional" || item.kind === "early return")
          .map((item) => item.expression)
      ).toEqual(expect.arrayContaining([expect.stringContaining("props.open")]));
    }
  });
}

for (const [name, assignment] of [
  ["with no reassignment is followed", ""],
  ["reassigned in its declaring module is unread", "lines = <span />;"],
] as const) {
  test(`an imported module helper ${name}`, () => {
    const root = directory();
    writeFileSync(
      join(root, "lines.tsx"),
      `
        export function Field() { return <input />; }
        export let lines = <Field />;
        ${assignment}
      `
    );
    writeFileSync(
      join(root, "host.tsx"),
      `
        import { lines } from "./lines";
        export function Host() { return <main>{lines}</main>; }
      `
    );
    const program = readProgram(root);
    const host = program.comps.get("host.tsx#Host");
    const field = program.usesById.get("lines.tsx#Field")?.[0]?.element;
    if (host === undefined || field === undefined) {
      throw new Error("the fixture needs Host and Field in separate modules");
    }
    const walked = walkUp(program, field, host);
    expect(
      walked.items.filter((item) => item.kind === "helper").map((item) => item.expression)
    ).toEqual(["lines"]);
    if (assignment) {
      expect(walked.unread).toEqual([expect.stringContaining("lines.tsx:")]);
    } else {
      expect(walked.unread).toEqual([]);
      expect(
        walked.items.filter((item) => item.kind === "element").map((item) => item.expression)
      ).toEqual(["<main>"]);
    }
  });
}
