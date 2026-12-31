import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { ApiError, api, type WriteRequest } from "../../api/client";
import { SendStoppedError } from "../writes/keyed-write";
import { assembleTree } from "./assemble";
import { keptLinesEntry, keptLinesSignedOut } from "./kept-lines";
import { KEY, treeNode } from "./tree-fixtures";
import {
  forgetTreeLineStores,
  type LinesPage,
  NEW_POST_PAUSE_MS,
  POST_PAUSE_MS,
  RETRY_MS,
  resetTreeLineStores,
  treeLineStore,
} from "./tree-line-store";
import { type Line, type LineKind, rowLine, type StoredNode, storedRowId } from "./tree-lines";
import { TREE_WORDS } from "./tree-words";

const STORED = {
  check: "check",
  post: "comment",
  question: "ask",
  requirement: "requirement",
} as const satisfies Record<LineKind, StoredNode["kind"]>;

const KINDS = Object.keys(STORED) as LineKind[];

const OLD = "Old words.";
const FIRST = "Not for others.";
const LAST = "The last words.";

const MADE_ENTRY = `${keptLinesEntry("alice", KEY)}:made`;
const SAVED = "saved";
const NEW = "line:new";

interface Op {
  readonly node?: string;
  readonly under?: string;
  readonly fields?: { readonly negative_control?: string };
  readonly kind?: "requirement" | "check";
  readonly op: "create" | "set" | "text";
  readonly revision?: string;
  readonly text?: string;
}

interface SentBody {
  readonly under?: string;
  readonly body?: string;
  readonly ops?: readonly Op[];
  readonly question?: string;
}

interface Row {
  readonly kind: StoredNode["kind"];
  negative: string;
  revision: number;
  text: string;
  readonly was: string[];
}

interface Sent {
  readonly key: string;
  readonly request: WriteRequest;
  readonly words: string;
}

type Network = "cut" | "lose" | "up";
type KeyedOutcome = { readonly answer: unknown } | { readonly error: Error };

function oneRequestPerKey() {
  const held = new Map<string, { readonly asked: string; readonly outcome: KeyedOutcome }>();
  return (
    { key, request }: { readonly key: string; readonly request: WriteRequest },
    write: () => KeyedOutcome
  ): KeyedOutcome => {
    const asked = JSON.stringify(request);
    const before = held.get(key) ?? { asked, outcome: write() };
    held.set(key, before);
    if (before.asked === asked) return before.outcome;
    return { error: new ApiError(422, { code: "KEY_REUSED", error: "The key has another." }) };
  };
}

afterEach(() => {
  resetTreeLineStores();
  window.localStorage.clear();
});

const wordsOf = ({ body, ops = [], question }: SentBody): string =>
  body ?? question ?? ops.find((op) => op.text !== undefined)?.text ?? "";

const parent = treeNode({ id: "r", kind: "requirement", text: "The log keeps its order." });

function issueServer() {
  const rows = new Map<string, Row>();
  const sent: Sent[] = [];
  const held: { readonly land: () => void; readonly lose: () => void }[] = [];
  const state: { network: Network | "hold"; refuse?: ApiError } = { network: "up" };
  const once = oneRequestPerKey();

  const write = ({ body, method, path }: WriteRequest): KeyedOutcome => {
    if (state.refuse !== undefined) return { error: state.refuse };
    const ask = body as SentBody;
    const { ops = [] } = ask;
    const kind = ops[0]?.kind ?? (path.endsWith("/asks") ? "ask" : "comment");
    const isCreate = method === "POST" && (ops.length === 0 || ops[0]?.op === "create");
    const named = (ops[0]?.node ?? path).split("/");
    const id = isCreate ? `n${rows.size}` : (named.find((each) => rows.has(each)) ?? "");
    const row = rows.get(id) ?? { kind, negative: "", revision: 0, text: "", was: [] };
    if (!isCreate && ops.some(({ revision }) => revision !== String(row.revision))) {
      const current_revision = String(row.revision);
      const changed = { code: "NODE_CHANGED", current_revision, error: "It changed." };
      return { error: new ApiError(409, changed as never) };
    }
    const text = wordsOf(ask) === "" ? row.text : wordsOf(ask);
    const negative =
      ops.find(({ fields }) => fields !== undefined)?.fields?.negative_control ?? row.negative;
    if (isCreate || row.text !== text || row.negative !== negative) {
      row.was.push(text);
      Object.assign(row, { negative, revision: row.revision + 1, text });
    }
    rows.set(id, row);
    const address = `dispatch://${row.kind}/${id}`;
    const isNode = row.kind === "requirement" || row.kind === "check";
    return { answer: isNode ? { nodes: [{ address, revision: String(row.revision) }] } : { id } };
  };
  const send = spyOn(api, "send").mockImplementation(((
    request: WriteRequest,
    { key }: { readonly key: string }
  ) => {
    sent.push({ key, request, words: wordsOf(request.body as SentBody) });
    const { promise, reject, resolve } = Promise.withResolvers<unknown>();
    const lose = () => reject(new SendStoppedError());
    const land = () => {
      const outcome = once({ key, request }, () => write(request));
      if ("error" in outcome) reject(outcome.error);
      else resolve(outcome.answer);
    };
    if (state.network === "hold") held.push({ land, lose });
    else if (state.network === "cut") lose();
    else if (state.network === "up") land();
    else {
      once({ key, request }, () => write(request));
      lose();
    }
    return promise;
  }) as never);
  const tree = () =>
    assembleTree([
      parent,
      ...[...rows].map(([id, { kind, negative, revision, text }]) =>
        treeNode(
          {
            attributes: kind === "check" ? { negative_control: negative } : {},
            id,
            kind,
            text,
            ...(kind === "requirement" || kind === "check" ? { revision: String(revision) } : {}),
          },
          parent
        )
      ),
    ]);
  return { held, restore: () => send.mockRestore(), rows, sent, state, tree };
}

type Server = ReturnType<typeof issueServer>;

function openTab(server: Server) {
  const store = treeLineStore("alice", KEY);
  forgetTreeLineStores();
  const created: string[] = [];
  const asked = { reads: 0 };
  const page: { current: LinesPage } = {
    current: {
      client: new QueryClient(),
      datePicker: { current: null },
      live: null,
      onCreated: (_, { id }) => created.push(id),
      readAgain: () => {
        asked.reads += 1;
      },
      readAt: 1,
      treeNow: { current: server.tree() },
    },
  };
  const show = (live: string | null) => {
    page.current = { ...page.current, live };
  };
  const line = (key: string) => store.snapshot().lines.find((each) => each.key === key);
  const savedLine = (): Line => {
    const [id, { kind }] = [...server.rows][0] as [string, Row];
    const row = page.current.treeNow.current.rows.get(storedRowId({ id, kind }));
    const made = row === undefined ? undefined : rowLine(row);
    if (made === undefined) throw new Error("the tree holds no saved row");
    return made;
  };
  const leave = (key: string) => {
    show(null);
    store.leave(key);
  };
  const type = (key: string, text: string) => {
    show(key);
    store.type(key, text);
  };
  return {
    asked,
    close: store.attach(page),
    created,
    leave,
    line,
    page,
    read: (tree = server.tree()) => {
      const readAt = page.current.readAt + 1;
      page.current = { ...page.current, readAt, treeNow: { current: tree } };
      store.treeRead(readAt);
    },
    savedLine,
    show,
    store,
    type,
    write: (key: string, text: string) => {
      type(key, text);
      leave(key);
    },
  };
}

type Tab = ReturnType<typeof openTab>;

const heard = () =>
  window.dispatchEvent(new StorageEvent("storage", { key: keptLinesEntry("alice", KEY) }));

const beginNew = (tab: Tab, kind: LineKind): string => {
  tab.store.open({
    after: null,
    key: NEW,
    kind,
    parent: "requirement/r",
    text: "",
    ...(kind === "check" ? { negative: "N0" } : {}),
  });
  return NEW;
};

const openSaved = (tab: Tab): string => {
  const line = tab.savedLine();
  tab.store.open(line);
  return line.key;
};

const saveRow = ({ rows }: Server, kind: LineKind) =>
  rows.set(SAVED, {
    kind: STORED[kind],
    negative: kind === "check" ? "N0" : "",
    revision: 1,
    text: OLD,
    was: [OLD],
  });

async function onIssue(
  body: (server: Server, tab: () => Tab) => Promise<void>,
  kind?: LineKind
): Promise<void> {
  await onFakeClock(async () => {
    const server = issueServer();
    if (kind !== undefined) saveRow(server, kind);
    const tabs: Tab[] = [];
    try {
      await body(server, () => {
        const tab = openTab(server);
        tabs.push(tab);
        return tab;
      });
    } finally {
      for (const { close } of tabs) close();
      server.restore();
    }
  });
}

const RETRIES_MS = 60_000;

for (const kind of KINDS) {
  for (const row of ["new", "saved"] as const) {
    test(`words that a second tab wrote in a ${row} ${kind} and left, while the save of the first tab was out, are saved once both saves are answered`, () =>
      onIssue(
        async (server, tab) => {
          const [first, second] = [tab(), tab()];
          const key = row === "new" ? beginNew(first, kind) : openSaved(first);
          server.state.network = "hold";
          first.write(key, "First.");
          heard();
          second.write(key, "First and second.");
          heard();
          server.state.network = "up";
          for (const { land } of [...server.held]) {
            land();
            await tick(5);
          }
          for (const each of [first, second]) each.read();
          await tick(RETRIES_MS);
          expect([...server.rows.values()].map(({ text }) => text)).toEqual(["First and second."]);
          for (const each of [first, second]) expect(each.line(key)?.failed).toBeUndefined();
        },
        row === "saved" ? kind : undefined
      ));

    test(`words that a second tab wrote in a ${row} ${kind} and left are saved at the answer to the first tab, while the second one still waits for its own`, () =>
      onIssue(
        async (server, tab) => {
          const [first, second] = [tab(), tab()];
          const key = row === "new" ? beginNew(first, kind) : openSaved(first);
          server.state.network = "hold";
          first.write(key, "First.");
          heard();
          second.write(key, "First and second.");
          heard();
          server.state.network = "up";
          server.held[0]?.land();
          await tick(5);
          first.read();
          await tick(5_000);
          expect([...server.rows.values()].map(({ text }) => text)).toEqual(["First and second."]);
        },
        row === "saved" ? kind : undefined
      ));

    for (const going of ["closed", "left for another page of Dispatch"] as const) {
      test(`words that a second tab wrote in a ${row} ${kind}, and whose page was ${going} without leaving the row, are saved once the save of the first tab is answered`, () =>
        onIssue(
          async (server, tab) => {
            const first = tab();
            const key = row === "new" ? beginNew(first, kind) : openSaved(first);
            const second = tab();
            server.state.network = "hold";
            first.write(key, "First.");
            heard();
            second.type(key, "First and second.");
            heard();
            if (going === "closed") window.dispatchEvent(new Event("pagehide"));
            else second.close();
            server.state.network = "up";
            server.held[0]?.land();
            await tick(5);
            first.read();
            await tick(RETRIES_MS);
            expect([...server.rows.values()].map(({ text }) => text)).toEqual([
              "First and second.",
            ]);
          },
          row === "saved" ? kind : undefined
        ));
    }
  }

  test(`words that a second tab wrote in a saved ${kind} are saved two minutes after the last letter when that tab does nothing more`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      server.state.network = "hold";
      first.write(key, "First.");
      heard();
      second.type(key, "First and second.");
      heard();
      server.state.network = "up";
      server.held[0]?.land();
      await tick(5);
      first.read();
      await tick(NEW_POST_PAUSE_MS - 2_000);
      expect(server.rows.get(SAVED)?.text).toBe("First.");
      await tick(4_000);
      expect(server.rows.get(SAVED)?.text).toBe("First and second.");
    }, kind));

  test(`words typed again in a saved ${kind} in a second tab are saved when a late read of them, as they were saved before, reaches the first tab before it hears of them`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "Together.");
      heard();
      second.show(key);
      second.leave(key);
      await tick(5);
      heard();
      const late = server.tree();
      second.read();
      second.write(key, "Newer.");
      await tick(5);
      second.read();
      expect(server.rows.get(SAVED)?.text).toBe("Newer.");
      heard();
      second.type(key, "Together.");
      first.read(late);
      second.leave(key);
      await tick(5);
      for (const each of [first, second]) each.read();
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe("Together.");
    }, kind));

  for (const going of ["before it saved them", "while their save is out"] as const) {
    test(`words of a saved ${kind} from a second tab that was answered first and closed ${going} are saved by the first tab at its own answer`, () =>
      onIssue(async (server, tab) => {
        const first = tab();
        const key = openSaved(first);
        server.state.network = "hold";
        first.write(key, "First.");
        const second = tab();
        second.read();
        await tick(5);
        expect(server.held).toHaveLength(2);
        server.held[1]?.land();
        await tick(5);
        second.read();
        if (going === "while their save is out") second.write(key, "First and second.");
        else second.type(key, "First and second.");
        await tick(5);
        expect(server.held).toHaveLength(going === "while their save is out" ? 3 : 2);
        second.close();
        heard();
        server.state.network = "up";
        server.held[0]?.land();
        await tick(5);
        first.read();
        await tick(5_000);
        expect(server.rows.get(SAVED)?.text).toBe("First and second.");
        expect(first.line(key)?.failed).toBeUndefined();
      }, kind));
  }

  test(`half of an edit typed in a saved ${kind} while its save is out is not sent by a tab that is loaded meanwhile and gets its answer later`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      const key = openSaved(first);
      server.state.network = "hold";
      first.write(key, "First.");
      first.type(key, "First. Hal");
      const loaded = tab();
      loaded.read();
      await tick(5);
      expect(server.held).toHaveLength(2);
      server.state.network = "up";
      server.held[0]?.land();
      await tick(5);
      heard();
      server.held[1]?.land();
      await tick(5);
      for (const each of [first, loaded]) each.read();
      await tick(POST_PAUSE_MS - 1_000);
      expect(server.rows.get(SAVED)?.text).toBe("First.");
      first.write(key, "First. Half.");
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe("First. Half.");
      expect(first.line(key)?.failed).toBeUndefined();
    }, kind));

  test(`half of an edit typed in a saved ${kind} is not sent by a tab that is loaded meanwhile and has another row to send`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      first.store.open({ ...(beginOf(kind) as Line), key: "line:beside" });
      server.state.network = "hold";
      first.write("line:beside", "Beside it.");
      const key = openSaved(first);
      first.type(key, "Hal");
      server.state.network = "up";
      const loaded = tab();
      loaded.read();
      await tick(POST_PAUSE_MS - 1_000);
      expect(server.rows.get(SAVED)?.text).toBe(OLD);
      expect([...server.rows.values()].map(({ text }) => text)).toContain("Beside it.");
      first.write(key, "Half.");
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe("Half.");
    }, kind));

  for (const row of ["new", "saved"] as const) {
    test(`a letter typed after an older and a newer read of a ${row} ${kind}, which a second tab saved unchanged, gets no note that somebody changed it`, () =>
      onIssue(
        async (server, tab) => {
          const [first, second] = [tab(), tab()];
          const key = row === "new" ? beginNew(first, kind) : openSaved(first);
          first.type(key, "New words.");
          const older = server.tree();
          heard();
          second.show(key);
          second.leave(key);
          await tick(5);
          second.read();
          heard();
          first.read(older);
          await tick(5);
          first.read();
          await tick(5);
          first.write(key, "New words. More.");
          await tick(RETRIES_MS);
          first.read();
          await tick(RETRIES_MS);
          expect(first.line(key)?.failed).toBeUndefined();
          expect([...server.rows.values()].map(({ text }) => text)).toEqual(["New words. More."]);
        },
        row === "saved" ? kind : undefined
      ));
  }

  test(`words typed over the earlier ones of a saved ${kind} do not go over the newer ones of a second tab that types in another row meanwhile, and get a note`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "Temporary");
      heard();
      second.type(key, "Newer.");
      second.leave(key);
      await tick(5);
      first.type(key, "Temporary+");
      heard();
      second.store.open({ ...(beginOf(kind) as Line), key: "line:beside" });
      second.type("line:beside", "B");
      heard();
      first.read();
      first.leave(key);
      await tick(RETRIES_MS);
      first.read();
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe("Newer.");
      expect(first.line(key)).toMatchObject({
        failed: TREE_WORDS.notes.textChanged,
        text: "Temporary+",
      });
    }, kind));

  test(`words typed in a new ${kind} that a second tab saved go to that row without a note, also when the page is loaded again before it read the row`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = beginNew(first, kind);
      first.type(key, "New words.");
      heard();
      second.show(key);
      second.leave(key);
      await tick(5);
      heard();
      const older = first.page.current.treeNow.current;
      first.type(key, "New words. More.");
      first.close();
      const loaded = tab();
      loaded.show(key);
      loaded.read(older);
      await tick(5);
      loaded.leave(key);
      loaded.read();
      await tick(RETRIES_MS);
      loaded.read();
      await tick(RETRIES_MS);
      expect([...server.rows.values()].map(({ text }) => text)).toEqual(["New words. More."]);
      expect(loaded.line(key)?.failed).toBeUndefined();
    }));

  test(`a saved ${kind} opened again after a second tab saved its words, and its row ended here, takes the next words without a note`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "New words.");
      heard();
      second.show(key);
      second.leave(key);
      await tick(5);
      heard();
      first.leave(key);
      first.read();
      first.store.drop([key]);
      await tick(5);
      first.store.open(first.savedLine());
      first.write(key, "New words. More.");
      await tick(RETRIES_MS);
      first.read();
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe("New words. More.");
      expect(first.line(key)?.failed).toBeUndefined();
    }, kind));

  for (const ending of ["is answered", "is lost", "was lost before"] as const) {
    for (const asleep of [false, true]) {
      test(`a new ${kind} open in one tab, whose create ${ending} after a second tab stored the row, keeps its field and its place${asleep ? ", also when the first tab slept meanwhile" : ""}; the next letters go over the stored row, and no second row is made`, () =>
        onIssue(async (server, tab) => {
          const first = tab();
          const key = beginNew(first, kind);
          first.store.open({ ...(first.line(key) as Line), key: "line:beside", text: "" });
          first.store.type("line:beside", "Beside it.");
          server.state.network = "hold";
          first.write(key, "Begun.");
          const early = ending === "is answered" ? tab() : undefined;
          first.type(key, "Begun. M");
          if (ending === "was lost before") {
            server.held[0]?.lose();
            await tick(5);
          }
          const order = () => first.store.snapshot().lines.map((each) => each.key);
          expect(order()).toEqual([key, "line:beside"]);

          server.state.network = "up";
          server.held[1]?.land();
          const second = early ?? tab();
          await tick(5);
          second.show(key);
          second.leave(key);
          await tick(5);
          second.read();
          expect([...server.rows.values()].map(({ text }) => text)).toEqual(["Begun. M"]);
          if (!asleep) heard();
          if (ending === "is lost") server.held[0]?.lose();
          else if (ending !== "was lost before") server.held[0]?.land();
          await tick(5);
          heard();
          await tick(5);
          expect(order(), "the open field was closed or moved").toEqual([key, "line:beside"]);
          expect(first.line(key)).toMatchObject({
            guess: { text: "Begun. M" },
            stored: { id: "n0", kind: STORED[kind] },
            text: "Begun. M",
          });
          expect(first.line(key)?.failed).toBeUndefined();
          expect(first.created).toEqual(ending === "is answered" ? ["n0"] : []);

          first.read();
          first.write(key, "Begun. More.");
          await tick(RETRIES_MS);
          expect([...server.rows.values()].map(({ text }) => text)).toEqual(["Begun. More."]);
          expect(first.line(key)?.failed).toBeUndefined();
        }));
    }
  }

  test(`a new ${kind} that a second tab stores while it is closed in the first leaves the first`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      const key = beginNew(first, kind);
      server.state.network = "hold";
      first.write(key, "Begun.");
      tab();
      await tick(5);
      server.held[1]?.land();
      await tick(5);
      heard();
      server.held[0]?.lose();
      await tick(RETRIES_MS);
      expect(first.line(key)).toBeUndefined();
      expect([...server.rows.values()].map(({ text }) => text)).toEqual(["Begun."]);
    }));

  for (const record of ["with", "without"] as const) {
    test(`a new ${kind} whose save got no answer and that a second tab stored, ${record} a record of the row it made: the letters typed since go to that row`, () =>
      onIssue(async (server, tab) => {
        const first = tab();
        const key = beginNew(first, kind);
        server.state.network = "cut";
        first.write(key, "Begun.");
        first.show(key);
        await tick(5);
        server.state.network = "up";
        const second = tab();
        await tick(5);
        second.read();
        if (record === "without") window.localStorage.removeItem(MADE_ENTRY);
        heard();
        await tick(RETRIES_MS);
        first.write(key, "Begun. More.");
        await tick(5);
        first.read();
        await tick(RETRIES_MS);
        expect([...server.rows.values()].map(({ was }) => was)).toEqual([
          ["Begun.", "Begun. More."],
        ]);
        expect(first.line(key)?.failed).toBeUndefined();
      }));
  }

  test(`a new ${kind} that was never sent from its own tab and that a second tab stored takes the letters typed since, and no second row is made`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = beginNew(first, kind);
      first.type(key, "Begun.");
      heard();
      second.show(key);
      second.leave(key);
      await tick(5);
      heard();
      await tick(2 * NEW_POST_PAUSE_MS);
      expect(server.sent.map(({ words }) => words)).toEqual(["Begun."]);
      first.write(key, "Begun. More.");
      first.read();
      await tick(5);
      expect([...server.rows.values()].map(({ was }) => was)).toEqual([["Begun.", "Begun. More."]]);
    }));

  test(`a new ${kind} whose save is refused for good after a second tab deleted the row goes out once more with the words written since, never with the refused ones`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = beginNew(first, kind);
      server.state.network = "hold";
      first.write(key, "Begun.");
      first.show(key);
      heard();
      second.store.type(key, "");
      second.store.remove(key);
      heard();
      server.state.refuse = new ApiError(400, { code: "INVALID", error: "It says no." });
      server.held[0]?.land();
      await tick(5);
      server.state.refuse = undefined;
      server.state.network = "up";
      first.write(key, "Begun again.");
      await tick(RETRIES_MS);
      expect(server.sent.map(({ words }) => words)).toEqual(["Begun.", "Begun again."]);
      expect(new Set(server.sent.map((each) => each.key)).size).toBe(2);
    }));

  test(`the letters typed in a new ${kind} that a second tab stored, and left before its own create is answered, go to that row`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      const key = beginNew(first, kind);
      server.state.network = "hold";
      first.write(key, "Begun.");
      const second = tab();
      await tick(5);
      first.show(key);
      server.held[1]?.land();
      await tick(5);
      heard();
      first.write(key, "Begun. And more.");
      first.read();
      await tick(5);
      expect(server.sent.map(({ words }) => words)).toEqual(["Begun.", "Begun."]);
      server.state.network = "up";
      server.held[0]?.land();
      await tick(5);
      expect([...server.rows.values()].map(({ text }) => text)).toEqual(["Begun. And more."]);
      second.close();
    }));

  test(`an open new ${kind} deleted in a second tab asks for a new read once its create is answered`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      const key = beginNew(first, kind);
      server.state.network = "hold";
      first.write(key, "Begun.");
      first.type(key, "Begun. And more.");
      const second = tab();
      second.store.type(key, "");
      second.store.remove(key);
      heard();
      const before = first.asked.reads;
      server.held[0]?.land();
      await tick(5);
      expect(first.asked.reads).toBe(before + 1);
      expect(first.line(key)?.stored).toBeDefined();
    }));

  test(`the words of a new ${kind}, typed again in a second tab before it read them, are not sent again by the first tab`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = beginNew(first, kind);
      first.type(key, "Begun.");
      heard();
      second.show(key);
      first.leave(key);
      await tick(5);
      first.show(key);
      heard();
      second.type(key, "");
      second.type(key, "Begun.");
      heard();
      first.leave(key);
      second.leave(key);
      await tick(5);
      for (const each of [first, second]) each.read();
      await tick(RETRIES_MS);
      expect(server.sent.map(({ words }) => words)).toEqual(["Begun."]);
      expect(second.line(key)?.failed).toBeUndefined();
    }));

  test(`a new ${kind} whose save got no answer and that a second tab stored sends no half words when its own next try is due`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      const key = beginNew(first, kind);
      server.state.network = "hold";
      first.write(key, "Begun.");
      const second = tab();
      await tick(5);
      server.held[0]?.lose();
      await tick(5);
      first.type(key, "Begun. Half");
      server.state.network = "up";
      server.held[1]?.land();
      await tick(RETRIES_MS);
      expect(server.sent.map(({ words }) => words)).toEqual(["Begun.", "Begun."]);
      first.write(key, "Begun. Half and whole.");
      await tick(5);
      expect([...server.rows.values()].map(({ text }) => text)).toEqual(["Begun. Half and whole."]);
      second.close();
    }));

  test(`a new ${kind} deleted in a second tab while a try of its own tab is out, which is answered that its key was used, is kept nowhere and sent by no tab loaded later`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = beginNew(first, kind);
      server.state.network = "cut";
      first.write(key, "Begun.");
      first.show(key);
      await tick(5);
      server.state.network = "hold";
      await tick(RETRY_MS[0]);
      expect(server.held).toHaveLength(1);
      heard();
      second.store.type(key, "");
      second.store.remove(key);
      heard();
      server.state.refuse = new ApiError(409, { code: "KEY_COMMITTED", error: "It was used." });
      server.held[0]?.land();
      await tick(5);
      heard();
      expect(window.localStorage.getItem(keptLinesEntry("alice", KEY))).toBeNull();
      const loaded = tab();
      loaded.read();
      await tick(RETRIES_MS);
      expect(server.sent).toHaveLength(2);
    }));

  for (const others of ["Newer.", OLD]) {
    test(`the edit of a saved ${kind} that got no answer and that a second tab wrote over with ${others === OLD ? "the words from before" : "newer words"} is not sent again, also when that tab is loaded again after a letter was typed`, () =>
      onIssue(async (server, tab) => {
        const [first, second] = [tab(), tab()];
        const key = openSaved(first);
        server.state.network = "cut";
        first.write(key, "Outdated.");
        first.show(key);
        await tick(5);
        heard();
        server.state.network = "up";
        second.write(key, others);
        await tick(5);
        second.read();
        await tick(5);
        expect(server.rows.get(SAVED)?.text).toBe(others);
        const before = server.sent.length;
        heard();
        first.type(key, "Newest");
        second.close();
        const loaded = tab();
        loaded.read();
        await tick(5);
        first.read();
        heard();
        first.write(key, "Newest.");
        await tick(5);
        first.read();
        await tick(RETRIES_MS);
        const since = () => server.sent.slice(before).map(({ words }) => words);
        if (others !== OLD) {
          expect(since()).toEqual([]);
          expect(first.line(key)).toMatchObject({
            failed: TREE_WORDS.notes.textChanged,
            text: "Newest.",
          });
          first.write(key, "Newest of all.");
          await tick(RETRIES_MS);
        }
        expect(since()).toEqual([others === OLD ? "Newest." : "Newest of all."]);
        expect(first.line(key)?.failed).toBeUndefined();
      }, kind));
  }

  test(`the words from before, typed again in the open field of a saved ${kind} after a second tab saved others, stay in the field with a note, and the next words go over the others`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "Temporary.");
      second.write(key, "Newer.");
      await tick(5);
      second.read();
      heard();
      first.write(key, OLD);
      first.read();
      await tick(5);
      expect(first.line(key)).toMatchObject({ failed: TREE_WORDS.notes.textChanged, text: OLD });
      expect(server.rows.get(SAVED)?.text).toBe("Newer.");
      first.write(key, `${OLD} And more.`);
      await tick(RETRIES_MS);
      first.read();
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe(`${OLD} And more.`);
    }, kind));

  for (const typist of ["a second tab", "the same tab"] as const) {
    test(`a saved ${kind} left without a change, while the read after a second tab's save is on its way, sends nothing of what ${typist} types in it since`, () =>
      onIssue(async (server, tab) => {
        const [first, second] = [tab(), tab()];
        const key = openSaved(first);
        first.show(key);
        first.type(key, "New");
        heard();
        second.write(key, "Newer.");
        await tick(5);
        second.read();
        heard();
        first.leave(key);
        const before = server.sent.length;
        const typing = typist === "a second tab" ? second : first;
        typing.store.open(typing.savedLine());
        typing.type(key, "Half");
        heard();
        first.read();
        await tick(5);
        expect(server.sent.slice(before).map(({ words }) => words)).toEqual([]);
        typing.write(key, "Half and whole.");
        await tick(RETRIES_MS);
        for (const each of [first, second]) each.read();
        await tick(RETRIES_MS);
        const isOverUnseenWords = typist === "the same tab";
        expect(typing.line(key)?.failed).toBe(
          isOverUnseenWords ? TREE_WORDS.notes.textChanged : undefined
        );
        expect(server.rows.get(SAVED)?.text).toBe(isOverUnseenWords ? "Newer." : "Half and whole.");
        typing.write(key, "All of it.");
        await tick(RETRIES_MS);
        expect(server.rows.get(SAVED)?.text).toBe("All of it.");
      }, kind));
  }

  test(`words written over a saved ${kind} that a second tab replaced go out also after a read that is older than its save`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "Temporary.");
      const older = server.tree();
      second.write(key, "Newer.");
      await tick(5);
      second.read();
      expect(first.asked.reads).toBe(0);
      heard();
      expect(first.asked.reads).toBe(1);
      first.write(key, "Newer. And more.");
      first.read(older);
      await tick(5);
      const isNode = kind === "requirement" || kind === "check";
      expect(server.sent.at(-1)?.words).toBe("Newer. And more.");
      first.read();
      await tick(RETRIES_MS);
      expect(first.line(key)?.failed).toBe(isNode ? TREE_WORDS.notes.textChanged : undefined);
    }, kind));

  test(`a save of a saved ${kind} that got no answer is tried again, with its own words, while a second tab types on in the row`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      server.state.network = "hold";
      first.write(key, "First.");
      first.write(key, "First. Then.");
      heard();
      second.type(key, "First. Then. Half");
      heard();
      server.held[0]?.lose();
      await tick(RETRY_MS[0] + 500);
      expect(server.sent.map(({ words }) => words)).toEqual(["First.", "First."]);
      expect(server.sent[1]?.key).toBe(server.sent[0]?.key as string);
    }, kind));

  test(`the field of a saved ${kind} that a second tab emptied to write anew stays empty when the first tab reads the tree`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "New");
      heard();
      second.write(key, "Newer.");
      await tick(5);
      second.read();
      heard();
      first.leave(key);
      second.store.open(second.savedLine());
      second.type(key, "Newer. Half");
      heard();
      second.type(key, "");
      heard();
      first.read();
      await tick(5);
      heard();
      expect(second.line(key)?.text).toBe("");
      second.write(key, "Written anew.");
      await tick(5);
      expect(server.rows.get(SAVED)?.text).toBe("Written anew.");
    }, kind));

  test(`the first tab writes on in a saved ${kind} that a second tab saved and opened again, and no note says that somebody changed it`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "Temporary.");
      second.write(key, "Newer.");
      await tick(5);
      second.read();
      heard();
      first.read();
      second.store.open(second.savedLine());
      second.type(key, "Newer. Half");
      heard();
      first.write(key, "Newer. Half and whole.");
      await tick(5);
      first.read();
      await tick(RETRIES_MS);
      expect(first.line(key)?.failed).toBeUndefined();
      expect(server.rows.get(SAVED)?.text).toBe("Newer. Half and whole.");
    }, kind));

  test(`a late answer to the save of a saved ${kind} sends nothing of what a second tab types in it since`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      server.state.network = "hold";
      first.write(key, "First.");
      first.write(key, "First. Then.");
      heard();
      second.type(key, "First. Then. Half");
      heard();
      server.state.network = "up";
      server.held[0]?.land();
      await tick(5);
      expect(server.sent.map(({ words }) => words)).toEqual(["First."]);
      second.write(key, "First. Then. Half and whole.");
      await tick(RETRIES_MS);
      for (const each of [first, second]) each.read();
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe("First. Then. Half and whole.");
    }, kind));

  for (const when of ["before", "after"] as const) {
    test(`the words of a saved ${kind} that a second tab replaced, typed again ${when} the replaced words were read, stay in the field with a note`, () =>
      onIssue(async (server, tab) => {
        const [first, second] = [tab(), tab()];
        const key = openSaved(first);
        first.type(key, "Temporary.");
        second.write(key, "Newer.");
        await tick(5);
        second.read();
        heard();
        if (when === "after") first.read();
        first.type(key, "");
        first.write(key, "Temporary.");
        first.read();
        await tick(5);
        first.read();
        await tick(RETRIES_MS);
        expect(server.rows.get(SAVED)?.text).toBe("Newer.");
        expect(first.line(key)).toMatchObject({
          failed: TREE_WORDS.notes.textChanged,
          text: "Temporary.",
        });
        first.write(key, "Temporary. And more.");
        await tick(RETRIES_MS);
        first.read();
        await tick(RETRIES_MS);
        expect(server.rows.get(SAVED)?.text).toBe("Temporary. And more.");
      }, kind));
  }

  test(`the words of a saved ${kind} that a second tab saved, typed again in the first, send nothing and leave no note`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "Temporary.");
      heard();
      second.show(key);
      second.leave(key);
      await tick(5);
      second.read();
      heard();
      first.type(key, "");
      first.write(key, "Temporary.");
      first.read();
      await tick(RETRIES_MS);
      expect(server.sent.map(({ words }) => words)).toEqual(["Temporary."]);
      expect(first.line(key)?.failed).toBeUndefined();
    }, kind));
}

function beginOf(kind: LineKind): Partial<Line> {
  return {
    after: null,
    kind,
    parent: "requirement/r",
    text: "",
    ...(kind === "check" ? { negative: "N0" } : {}),
  };
}

const placesOf = (sent: readonly Sent[], words: string) =>
  sent
    .filter((each) => each.words === words)
    .map(({ request }) => {
      const { ops, under } = request.body as SentBody;
      return under ?? ops?.[0]?.under;
    });

async function withFullStorage(body: (fill: () => void) => Promise<void>): Promise<void> {
  let room = Number.POSITIVE_INFINITY;
  const own = window.localStorage;
  const used = () =>
    Array.from(
      { length: own.length },
      (_, at) => own.getItem(own.key(at) ?? "")?.length ?? 0
    ).reduce((sum, length) => sum + length, 0);
  const full = {
    clear: () => own.clear(),
    getItem: (name: string) => own.getItem(name),
    key: (index: number) => own.key(index),
    get length() {
      return own.length;
    },
    removeItem: (name: string) => own.removeItem(name),
    setItem: (name: string, value: string) => {
      const held = own.getItem(name)?.length ?? 0;
      if (used() - held + value.length > room) {
        throw new DOMException("It is full.", "QuotaExceededError");
      }
      own.setItem(name, value);
    },
  };
  Object.defineProperty(window, "localStorage", { configurable: true, value: full });
  try {
    await body(() => {
      room = used();
    });
  } finally {
    Object.defineProperty(window, "localStorage", { configurable: true, value: own });
  }
}

for (const kind of KINDS) {
  const beside = { ...(beginOf("requirement") as Line), key: "line:draft" };

  test(`a new ${kind} that the full storage of the browser did not take, and that got no answer, is still sent, once, after another tab made room`, () =>
    withFullStorage((fill) =>
      onIssue(async (server, tab) => {
        const [first, second] = [tab(), tab()];
        second.store.open(beside);
        second.type("line:draft", "A long draft. ".repeat(190));
        heard();
        fill();
        const kept = window.localStorage.getItem(keptLinesEntry("alice", KEY));
        const key = beginNew(first, kind);
        server.state.network = "cut";
        first.write(key, `${FIRST} ${"It is long. ".repeat(30)}`);
        await tick(5);
        expect(window.localStorage.getItem(keptLinesEntry("alice", KEY))).toBe(kept);
        second.type("line:draft", "A short draft.");
        heard();
        expect(first.line(key), "the row was dropped").toBeDefined();
        server.state.network = "up";
        await tick(RETRIES_MS);
        first.read();
        await tick(RETRIES_MS);
        expect([...server.rows.values()].map(({ was }) => was)).toEqual([
          [`${FIRST} ${"It is long. ".repeat(30)}`.trim()],
        ]);
      })
    ));

  test(`the newest words of a saved ${kind}, which the full storage of the browser did not take, stand and are sent after another tab made room`, () =>
    withFullStorage((fill) =>
      onIssue(async (server, tab) => {
        const [first, second] = [tab(), tab()];
        const key = openSaved(first);
        server.state.network = "cut";
        first.write(key, FIRST);
        await tick(5);
        second.store.open(beside);
        second.type("line:draft", "A long draft. ".repeat(140));
        heard();
        fill();
        const newest = `${LAST} ${"It is long. ".repeat(80)}`;
        first.type(key, newest);
        second.type("line:draft", "A short draft.");
        heard();
        expect(first.line(key)?.text, "the newest words were dropped").toBe(newest);
        server.state.network = "up";
        first.leave(key);
        await tick(RETRIES_MS);
        for (const each of [first, second]) each.read();
        await tick(RETRIES_MS);
        expect(server.rows.get(SAVED)?.text).toBe(newest.trim());
      }, kind)
    ));

  test(`the letters of a saved ${kind} that the full storage did not take stay with a note after a second tab saved other words`, () =>
    withFullStorage((fill) =>
      onIssue(async (server, tab) => {
        const [first, second] = [tab(), tab()];
        const key = openSaved(first);
        first.type(key, "Temporary.");
        fill();
        const newest = `Temporary. ${"It is long. ".repeat(80)}`;
        first.type(key, newest);
        second.write(key, "Newer.");
        await tick(5);
        second.read();
        heard();
        first.leave(key);
        first.read();
        await tick(RETRIES_MS);
        expect(first.line(key)).toMatchObject({
          failed: TREE_WORDS.notes.textChanged,
          text: newest,
        });
        expect(server.rows.get(SAVED)?.text).toBe("Newer.");
      }, kind)
    ));

  test(`the letters of a saved ${kind} that the full storage did not take are sent after a second tab saved the earlier ones`, () =>
    withFullStorage((fill) =>
      onIssue(async (server, tab) => {
        const [first, second] = [tab(), tab()];
        const key = openSaved(first);
        first.type(key, FIRST);
        heard();
        fill();
        const newest = `${FIRST} ${"It is long. ".repeat(80)}`;
        first.type(key, newest);
        second.show(key);
        second.leave(key);
        await tick(5);
        second.read();
        heard();
        expect(first.line(key)?.text).toBe(newest);
        first.leave(key);
        await tick(5);
        first.read();
        await tick(RETRIES_MS);
        expect(server.rows.get(SAVED)?.text).toBe(newest.trim());
      }, kind)
    ));

  for (const ending of ["is answered", "is lost"] as const) {
    test(`a reply written under a new ${kind} that a second tab stored goes under that row when the first tab's own create ${ending}`, () =>
      onIssue(async (server, tab) => {
        const first = tab();
        const key = beginNew(first, kind);
        server.state.network = "hold";
        first.write(key, "Begun.");
        const second = tab();
        await tick(5);
        const reply = () => {
          first.store.open({ ...(beginOf("post") as Line), key: "line:reply", parent: key });
          first.type("line:reply", "A reply.");
        };
        server.held[1]?.land();
        await tick(5);
        heard();
        reply();
        first.leave("line:reply");
        server.state.network = "up";
        if (ending === "is answered") server.held[0]?.land();
        else server.held[0]?.lose();
        await tick(5);
        for (const each of [first, second]) each.read();
        await tick(RETRIES_MS);
        const isNode = kind === "requirement" || kind === "check";
        const row = isNode ? `dispatch://${kind}/n0` : `dispatch://${KEY}/${STORED[kind]}/n0`;
        expect(placesOf(server.sent, "A reply.")).toEqual([row]);
        expect([...server.rows.values()].map(({ text }) => text)).toEqual(["Begun.", "A reply."]);
      }));
  }
}

for (const kind of KINDS) {
  test(`the end of a pause in one tab sends nothing of what a second tab types in the same saved ${kind}, and the finished words stand`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "One");
      heard();
      await tick(POST_PAUSE_MS - 1_000);
      second.type(key, "One t");
      heard();
      await tick(2_000);
      expect(server.sent.map(({ words }) => words)).toEqual([]);
      second.write(key, "One two.");
      heard();
      await tick(RETRIES_MS);
      expect(server.sent.map(({ words }) => words)).toEqual(["One two."]);
      expect(server.rows.get(SAVED)?.text).toBe("One two.");
    }, kind));

  test(`half of what a second tab types in a saved ${kind} is not sent by a tab that is loaded after the first one, which had not heard of it, left the page`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "One");
      heard();
      second.type(key, "One t");
      first.close();
      const loaded = tab();
      loaded.read();
      await tick(POST_PAUSE_MS - 1_000);
      expect(server.rows.get(SAVED)?.text).toBe(OLD);
      second.write(key, "One two.");
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe("One two.");
    }, kind));

  test(`half of what a second tab types in a saved ${kind} that the first tab put away is not sent by a tab that is loaded then`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "One");
      heard();
      second.type(key, "One t");
      first.store.remove(key);
      heard();
      second.read();
      const loaded = tab();
      loaded.read();
      await tick(POST_PAUSE_MS - 1_000);
      expect(server.rows.get(SAVED)?.text).toBe(OLD);
      second.write(key, "One two.");
      await tick(RETRIES_MS);
      second.read();
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe("One two.");
      expect(second.line(key)?.failed).toBeUndefined();
    }, kind));

  test(`an edit of a saved ${kind} over words that another tab typed and never saved is sent by a tab that is loaded later, without a note`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "Temporary.");
      heard();
      second.show(key);
      first.store.remove(key);
      heard();
      second.type(key, "Temporary. And more.");
      expect(second.line(key)?.guess?.text).toBe("Temporary.");
      second.close();
      const loaded = tab();
      loaded.read();
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe("Temporary. And more.");
      expect(loaded.line(key)?.failed).toBeUndefined();
    }, kind));

  test(`a second tab that is loaded while a save of a saved ${kind} is out sends nothing of what the first tab types since`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      const key = openSaved(first);
      server.state.network = "hold";
      first.write(key, "One.");
      first.type(key, "One. Half");
      server.held[0]?.land();
      server.state.network = "up";
      const second = tab();
      second.read();
      await tick(5);
      second.read();
      await tick(2_000);
      expect(server.sent.map(({ words }) => words)).not.toContain("One. Half");
      first.write(key, "One. Half and whole.");
      heard();
      for (const each of [first, second]) each.read();
      await tick(RETRIES_MS);
      for (const each of [first, second]) each.read();
      await tick(NEW_POST_PAUSE_MS);
      expect(server.sent.map(({ words }) => words)).not.toContain("One. Half");
      expect(server.rows.get(SAVED)?.text).toBe("One. Half and whole.");
    }, kind));

  test(`words typed in a saved ${kind} while its save was out, in a tab that crashed since, are sent by the next tab once they are two minutes old`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      const key = openSaved(first);
      server.state.network = "hold";
      first.write(key, "One.");
      first.type(key, "One. And two.");
      (first.store as unknown as { end: () => void }).end();
      server.state.network = "up";
      const second = tab();
      second.read();
      await tick(5);
      second.read();
      await tick(NEW_POST_PAUSE_MS - 2_000);
      expect(server.sent.map(({ words }) => words)).not.toContain("One. And two.");
      await tick(4_000);
      expect(server.rows.get(SAVED)?.text).toBe("One. And two.");
    }, kind));
}

for (const ending of ["gets no answer", "is refused"] as const) {
  test(`words typed after a pause ended while the save of a saved post was out wait for a pause of their own when that save ${ending}`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      const key = openSaved(first);
      server.state.network = "hold";
      first.type(key, "One");
      await tick(POST_PAUSE_MS);
      first.type(key, "One two");
      await tick(POST_PAUSE_MS);
      first.type(key, "One two thr");
      expect(server.sent.map(({ words }) => words)).toEqual(["One"]);
      server.state.network = "up";
      if (ending === "is refused") {
        server.state.refuse = new ApiError(400, { code: "REFUSED", error: "Not so." });
        server.held[0]?.land();
        await tick(5);
        delete server.state.refuse;
      } else server.held[0]?.lose();
      await tick(5);
      expect(server.sent.map(({ words }) => words)).toEqual(["One"]);
      first.type(key, "One two three.");
      await tick(RETRIES_MS);
      expect(server.sent.map(({ words }) => words)).not.toContain("One two thr");
      expect(server.rows.get(SAVED)?.text).toBe("One two three.");
    }, "post"));
}

for (const when of ["before", "after"] as const) {
  test(`a "Fails when" of a saved check that a second tab replaced, typed again ${when} the replaced one was read, stays in the field with a note`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.show(key);
      first.store.setNegative(key, "Temporary.");
      heard();
      second.show(key);
      second.store.setNegative(key, "Newer.");
      second.leave(key);
      await tick(5);
      second.read();
      heard();
      if (when === "after") first.read();
      first.store.setNegative(key, "");
      first.store.setNegative(key, "Temporary.");
      first.leave(key);
      first.read();
      await tick(5);
      first.read();
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.negative).toBe("Newer.");
      expect(first.line(key)).toMatchObject({
        failed: TREE_WORDS.notes.textChanged,
        negative: "Temporary.",
      });
    }, "check"));
}

test("more words of a new post that a second tab saved, whose save is lost before the server had it, are sent again without a note once the row is read", () =>
  onIssue(async (server, tab) => {
    const [first, second] = [tab(), tab()];
    const key = beginNew(first, "post");
    first.type(key, "New words.");
    const older = server.tree();
    heard();
    second.show(key);
    second.leave(key);
    await tick(5);
    second.read();
    heard();
    server.state.network = "cut";
    first.write(key, "New words. More.");
    first.read(older);
    await tick(5);
    first.read(older);
    await tick(5);
    expect([...server.rows.values()].map(({ text }) => text)).toEqual(["New words."]);
    server.state.network = "up";
    first.read();
    await tick(RETRIES_MS);
    expect([...server.rows.values()].map(({ text }) => text)).toEqual(["New words. More."]);
    expect(first.line(key)?.failed).toBeUndefined();
  }));

test("a letter typed and taken back in a new requirement that a second tab saved leaves no note once the row is read, and nothing is sent", () =>
  onIssue(async (server, tab) => {
    const [first, second] = [tab(), tab()];
    const key = beginNew(first, "requirement");
    first.type(key, "It holds.");
    const older = server.tree();
    heard();
    second.show(key);
    second.leave(key);
    await tick(5);
    second.read();
    heard();
    first.type(key, "It holds.x");
    first.write(key, "It holds.");
    first.read(older);
    await tick(5);
    first.read(older);
    await tick(5);
    expect(first.line(key)?.failed).toBeDefined();
    const before = server.sent.length;
    first.read();
    await tick(RETRIES_MS);
    expect(first.line(key)?.failed).toBeUndefined();
    expect(server.sent).toHaveLength(before);
    expect([...server.rows.values()].map(({ text }) => text)).toEqual(["It holds."]);
  }));

for (const hears of ["both changes", "the last change only"] as const) {
  test(`a changed "Fails when" of a new check that a second tab saved with another one is saved or has a note, when the first tab emptied the main field and hears ${hears}`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = beginNew(first, "check");
      first.type(key, "It holds.");
      heard();
      second.show(key);
      second.store.setNegative(key, "N1");
      if (hears === "both changes") heard();
      second.leave(key);
      await tick(5);
      heard();
      first.type(key, "");
      first.store.setNegative(key, "N2");
      first.leave(key);
      await tick(5);
      first.read();
      await tick(RETRIES_MS);
      first.read();
      await tick(RETRIES_MS);
      const isSaved = [...server.rows.values()][0]?.negative === "N2";
      const isNoted = first.line(key)?.failed === TREE_WORDS.notes.textChanged;
      expect({ isNoted, isSaved }).toEqual({
        isNoted: hears === "the last change only",
        isSaved: hears === "both changes",
      });
      if (isNoted) expect(first.line(key)?.negative).toBe("N2");
    }));
}

test("the record of the rows made gives way to the words of a row when the storage of the browser is full", () =>
  withFullStorage((fill) =>
    onIssue(async (_, tab) => {
      const first = tab();
      first.write(beginNew(first, "post"), "Begun.");
      await tick(5);
      expect(window.localStorage.getItem(MADE_ENTRY)).toContain(NEW);
      const next = "line:next";
      first.store.open({ ...(beginOf("post") as Line), key: next });
      fill();
      first.type(next, "It is kept.");
      expect(window.localStorage.getItem(keptLinesEntry("alice", KEY))).toContain("It is kept.");
    })
  ));

test("the record of the rows made ends with the person's sign-out", () =>
  onIssue(async (_, tab) => {
    const first = tab();
    first.write(beginNew(first, "post"), "Begun.");
    await tick(5);
    expect(window.localStorage.getItem(MADE_ENTRY)).toContain(NEW);
    keptLinesSignedOut("alice");
    expect(window.localStorage.getItem(MADE_ENTRY)).toBeNull();
  }));

test("the records of the rows made in other issues give way to the words of a row when the storage of the browser is full", () =>
  withFullStorage((fill) =>
    onIssue(async (_, tab) => {
      const elsewhere = `${keptLinesEntry("alice", "OTHER-7")}:made`;
      window.localStorage.setItem(
        elsewhere,
        JSON.stringify([["line:a", { id: "n", kind: "ask" }]])
      );
      const first = tab();
      first.store.open({ ...(beginOf("post") as Line), key: NEW });
      fill();
      first.type(NEW, "It is kept.");
      expect(window.localStorage.getItem(keptLinesEntry("alice", KEY))).toContain("It is kept.");
    })
  ));
