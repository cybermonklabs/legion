import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import { createElement } from "react";

import { keptTab } from "../../__tests__/kept-sends-harness";
import { DraftsNotKept } from "../inbox/DraftsNotKept";
import { REPLY_DRAFTS } from "../inbox/reply-drafts";
import { createDraftStore, DRAFT_KEPT_UNITS, draftStore, STORE_KEPT_UNITS } from "./draft-store";

const entry = (key: string) => `dispatch.draft:answer:${key}`;

function notKeptWords(): string {
  return screen.queryByTestId("drafts-not-kept")?.textContent ?? "(nothing said)";
}

function storageWithRoomFor(units: number, storage: Storage = keptTab().storage): Storage {
  const held = () =>
    Array.from({ length: storage.length }, (_, index) => storage.key(index) ?? "").reduce(
      (total, name) => total + name.length + (storage.getItem(name)?.length ?? 0),
      0
    );
  return {
    clear: () => storage.clear(),
    getItem: (name) => storage.getItem(name),
    key: (index) => storage.key(index),
    get length() {
      return storage.length;
    },
    removeItem: (name) => storage.removeItem(name),
    setItem: (name, value) => {
      const replaced = storage.getItem(name);
      const freed = replaced === null ? 0 : name.length + replaced.length;
      if (held() - freed + name.length + value.length > units) {
        throw new DOMException("The quota has been exceeded.", "QuotaExceededError");
      }
      storage.setItem(name, value);
    },
  };
}

test("a draft is kept in the tab, and the next page load takes it up once the same person signs in", () => {
  const { storage } = keptTab();
  const before = createDraftStore("answer", storage);
  before.signedIn("alice");
  before.set("ask-1", "My answer");
  const after = createDraftStore("answer", storage);
  const beforeTheSignIn = after.read("ask-1");
  after.signedIn("alice");
  expect({ afterTheSignIn: after.read("ask-1"), beforeTheSignIn }).toEqual({
    afterTheSignIn: "My answer",
    beforeTheSignIn: "",
  });
});

test("an owner can update a kept draft before sign-in without changing another owner's draft", () => {
  const { storage } = keptTab();
  const before = createDraftStore("answer", storage);
  before.signedIn("alice");
  before.set("ask-1", "My answer");
  before.set("ask-2", "To discard");
  const after = createDraftStore("answer", storage);
  after.updateKept("bob", "ask-1", () => "Not Bob's answer");
  expect(JSON.parse(storage.getItem(entry("ask-1")) ?? "null")).toEqual({
    login: "alice",
    text: "My answer",
    version: 1,
  });
  after.updateKept("alice", "ask-1", (text) => `${text} updated`);
  after.updateKept("alice", "ask-2", () => "");
  expect(storage.getItem(entry("ask-2"))).toBeNull();
  expect(after.read("ask-1")).toBe("");
  after.signedIn("alice");
  expect(after.read("ask-1")).toBe("My answer updated");
});

test("the next page load hides another reader's saved draft without erasing it", () => {
  const { storage } = keptTab();
  const before = createDraftStore("answer", storage);
  before.signedIn("alice");
  before.set("ask-1", "My answer");
  const after = createDraftStore("answer", storage);
  after.signedIn("bob");
  expect({ kept: storage.getItem(entry("ask-1")), read: after.read("ask-1") }).toEqual({
    kept: JSON.stringify({ login: "alice", text: "My answer", version: 1 }),
    read: "",
  });
});

test("switching readers hides the outgoing draft, and a return restores it", () => {
  const { storage } = keptTab();
  const store = createDraftStore("answer", storage);
  store.signedIn("alice");
  store.set("ask-1", "My answer");
  const original = JSON.stringify({ login: "alice", text: "My answer", version: 1 });
  store.signedIn(undefined);
  const lapsed = { kept: storage.getItem(entry("ask-1")) !== null, read: store.read("ask-1") };
  store.signedIn("bob");
  const reloaded = createDraftStore("answer", storage);
  reloaded.signedIn("alice");
  expect({
    afterBob: { kept: storage.getItem(entry("ask-1")), read: store.read("ask-1") },
    lapsed,
    reloadedForAlice: reloaded.read("ask-1"),
  }).toEqual({
    afterBob: { kept: original, read: "" },
    lapsed: { kept: true, read: "My answer" },
    reloadedForAlice: "My answer",
  });
});

test("an account switch restores the incoming reader's kept draft", () => {
  const { storage } = keptTab();
  const store = createDraftStore("answer", storage);
  store.signedIn("alice");
  store.set("ask-1", "Alice's answer");
  const incoming = JSON.stringify({ login: "bob", text: "Bob's answer", version: 1 });
  storage.setItem(entry("ask-2"), incoming);
  store.signedIn("bob");
  expect({
    incoming: store.read("ask-2"),
    incomingKept: storage.getItem(entry("ask-2")),
    outgoing: store.read("ask-1"),
  }).toEqual({ incoming: "Bob's answer", incomingKept: incoming, outgoing: "" });
});

test.each([
  ["alice", "bob"],
  ["bob", "alice"],
])("the kept draft for %s is safe when %s types at the same address", (first, second) => {
  const { storage } = keptTab();
  const store = createDraftStore("answer", storage);
  const key = "ask-1";
  store.signedIn(first);
  store.set(key, "First reader's answer");
  const original = JSON.stringify({ login: first, text: "First reader's answer", version: 1 });
  store.signedIn(second);
  expect(store.read(key)).toBe("");
  render(createElement(DraftsNotKept));

  act(() => store.set(key, "Second reader's answer"));
  const attempted = {
    kept: storage.getItem(entry(key)),
    text: store.read(key),
    notice: notKeptWords(),
  };
  act(() => store.set(key, ""));
  expect(storage.getItem(entry(key))).toBe(original);
  expect(notKeptWords()).toBe("(nothing said)");
  act(() => store.signedIn(first));
  expect(store.read(key)).toBe("First reader's answer");
  expect(attempted).toEqual({
    kept: original,
    text: "Second reader's answer",
    notice:
      "This draft could not be saved in this tab. It stays on this page until you reload or switch readers.",
  });
});

test("the page asks before leaving while a draft could not be saved", () => {
  const { storage } = keptTab();
  const store = createDraftStore("answer", storage);
  const asksBeforeLeaving = () => {
    const leaving = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(leaving);
    return leaving.defaultPrevented;
  };

  try {
    store.signedIn("alice");
    store.set("ask-1", "Alice's saved answer");
    expect(asksBeforeLeaving()).toBe(false);

    store.signedIn("bob");
    store.set("ask-1", "Bob's unsaved answer");
    expect(asksBeforeLeaving()).toBe(true);

    store.set("ask-2", "x".repeat(DRAFT_KEPT_UNITS + 1));
    store.set("ask-1", "");
    expect(asksBeforeLeaving()).toBe(true);
    store.set("ask-2", "");
    expect(asksBeforeLeaving()).toBe(false);

    store.set("ask-1", "Bob's next unsaved answer");
    expect(asksBeforeLeaving()).toBe(true);
    store.signedOut("bob");
    expect(asksBeforeLeaving()).toBe(false);
    store.signedIn("alice");
    expect(store.read("ask-1")).toBe("Alice's saved answer");
  } finally {
    store.signedOut("bob");
    store.signedOut("alice");
  }
});

test("the first load drops every entry of a store the app no longer has, and none of one it has", () => {
  const { storage } = keptTab();
  const kept = (login: string, text: string) => JSON.stringify({ login, text, version: 1 });
  storage.setItem("dispatch.draft:retired:ask-1", kept("alice", "A draft of a retired store"));
  storage.setItem("dispatch.draft:reply:ask-2", kept("bob", "Bob's reply"));
  createDraftStore("answer", storage).signedIn("alice");
  expect({
    known: storage.getItem("dispatch.draft:reply:ask-2"),
    retired: storage.getItem("dispatch.draft:retired:ask-1"),
  }).toEqual({ known: kept("bob", "Bob's reply"), retired: null });
});

test("the first load gives a Threads reply box the draft an older page kept under its former name, unless it holds its own", () => {
  const { storage } = keptTab();
  const kept = (body: string) =>
    JSON.stringify({
      login: "alice",
      text: JSON.stringify({ body, replacement: "" }),
      version: 1,
    });
  const at = (box: string, place: string) => JSON.stringify([box, "thread-1", place]);
  const unsent = (key: string) => `dispatch.draft:unsent:${key}`;
  storage.setItem(unsent(at("threads-message", "foot")), kept("At the foot"));
  storage.setItem(unsent(at("threads-message", "post-1")), kept("Under a post"));
  storage.setItem(unsent(at("threads-message", "post-2")), kept("The older words"));
  storage.setItem(unsent(at("threads-reply", "post-2")), kept("The box's own words"));
  const store = createDraftStore("unsent", storage);
  store.signedIn("alice");
  const body = (place: string) => JSON.parse(store.read(at("threads-reply", place))).body;
  expect(["foot", "post-1", "post-2"].map(body)).toEqual([
    "At the foot",
    "Under a post",
    "The box's own words",
  ]);
  expect(storage.getItem(unsent(at("threads-message", "foot")))).toBeNull();
  expect(store.read(at("threads-message", "post-2"))).toContain("The older words");
});

test("the first load gives a comment's editor the unsent and the away draft an older outline kept under its former name", () => {
  const { storage } = keptTab();
  const kept = (text: string) => JSON.stringify({ login: "alice", text, version: 1 });
  const at = (name: string) => JSON.stringify([name, "comment-1"]);
  storage.setItem(`dispatch.draft:unsent:${at("threads-comment-edit")}`, kept("Words not saved"));
  storage.setItem(`dispatch.draft:away:${at("threads-comment-edit")}`, kept("Words kept away"));
  const unsent = createDraftStore("unsent", storage);
  unsent.signedIn("alice");
  const away = createDraftStore("away", storage);
  away.signedIn("alice");
  expect({
    away: away.read(at("comment-edit")),
    former: storage.getItem(`dispatch.draft:unsent:${at("threads-comment-edit")}`),
    unsent: unsent.read(at("comment-edit")),
  }).toEqual({ away: "Words kept away", former: null, unsent: "Words not saved" });
});

const commentAt = (name: string) => JSON.stringify([name, "comment-1"]);
const commentEntry = (store: string, name: string) => `dispatch.draft:${store}:${commentAt(name)}`;
const keptAs = (login: string, text: unknown) =>
  JSON.stringify({ login, text: JSON.stringify(text), version: 1 });
const typed = (body: string) => ({ body, replacement: "" });
const keptAway = (body: string, replyTo: { readonly id: string } | null = null) => ({
  base: "The comment",
  draft: typed(body),
  owner: { issueKey: "INFRA-1", kind: "issue" },
  replyTo,
});

function firstLoad(storage: Storage, login = "alice") {
  const unsent = createDraftStore("unsent", storage);
  unsent.signedIn(login);
  const away = createDraftStore("away", storage);
  away.signedIn(login);
  const read = (store: typeof unsent, name: string) => {
    const text = store.read(commentAt(name));
    return text === "" ? "" : JSON.parse(text);
  };
  return {
    away: read(away, "comment-edit"),
    former: ["unsent", "away"].map((store) =>
      storage.getItem(commentEntry(store, "threads-comment-edit"))
    ),
    unsent: read(unsent, "comment-edit"),
  };
}

test("the first load joins into one draft the other words that an older outline and the card kept for one comment, the card's first", () => {
  const { storage } = keptTab();
  storage.setItem(
    commentEntry("unsent", "threads-comment-edit"),
    keptAs("alice", typed("Outline words"))
  );
  storage.setItem(commentEntry("unsent", "comment-edit"), keptAs("alice", typed("Card words")));
  storage.setItem(
    commentEntry("away", "threads-comment-edit"),
    keptAs("alice", [keptAway("Outline words kept"), keptAway("A reply", { id: "comment-2" })])
  );
  storage.setItem(
    commentEntry("away", "comment-edit"),
    keptAs("alice", [keptAway("Card words kept")])
  );
  expect(firstLoad(storage)).toEqual({
    away: [
      keptAway("Card words kept\n\nOutline words kept"),
      keptAway("A reply", { id: "comment-2" }),
    ],
    former: [null, null],
    unsent: typed("Card words\n\nOutline words"),
  });
});

test("the first load keeps one of the same words that an older outline and the card kept for one comment", () => {
  const { storage } = keptTab();
  for (const name of ["threads-comment-edit", "comment-edit"]) {
    storage.setItem(commentEntry("unsent", name), keptAs("alice", typed("The same words")));
    storage.setItem(commentEntry("away", name), keptAs("alice", [keptAway("The same kept")]));
  }
  expect(firstLoad(storage)).toEqual({
    away: [keptAway("The same kept")],
    former: [null, null],
    unsent: typed("The same words"),
  });
});

test.each([
  ["away", "unsent"],
  ["unsent", "away"],
] as const)(
  "the first load gives an older outline's %s draft the present name beside the card's %s one",
  (outline, card) => {
    const { storage } = keptTab();
    const words = { away: [keptAway("Kept away")], unsent: typed("Not saved") };
    storage.setItem(commentEntry(outline, "threads-comment-edit"), keptAs("alice", words[outline]));
    storage.setItem(commentEntry(card, "comment-edit"), keptAs("alice", words[card]));
    expect(firstLoad(storage)).toEqual({ ...words, former: [null, null] });
  }
);

test("the first load joins no words of another person to the reader's draft of a comment", () => {
  const { storage } = keptTab();
  storage.setItem(
    commentEntry("away", "threads-comment-edit"),
    keptAs("bob", [keptAway("Bob's words")])
  );
  storage.setItem(
    commentEntry("away", "comment-edit"),
    keptAs("alice", [keptAway("Alice's words")])
  );
  expect(firstLoad(storage)).toEqual({
    away: [keptAway("Alice's words")],
    former: [null, keptAs("bob", [keptAway("Bob's words")])],
    unsent: "",
  });
});

test("the first load keeps the draft under a Threads reply box's former name in a tab with no room left", () => {
  const { storage } = keptTab();
  const at = (box: string) => JSON.stringify([box, "thread-1", "foot"]);
  const older = `dispatch.draft:unsent:${at("threads-message")}`;
  const kept = JSON.stringify({ login: "alice", text: "Not sent yet", version: 1 });
  storage.setItem(older, kept);
  const store = createDraftStore("unsent", storageWithRoomFor(older.length + kept.length, storage));
  store.signedIn("alice");
  expect(store.read(at("threads-reply"))).toBe("Not sent yet");
});

test("the reply store takes up a reply that a store of text kept, as one written while the ask was settled", () => {
  const { storage } = keptTab();
  storage.setItem(
    "dispatch.draft:reply:ask-1",
    JSON.stringify({ login: "alice", text: "Ship it on Friday", version: 1 })
  );
  const replies = draftStore("reply", REPLY_DRAFTS, storage);
  replies.signedIn("alice");
  expect(replies.read("ask-1")).toEqual({ text: "Ship it on Friday", writtenSettled: true });
});

test("a reply the reply store keeps is its own words to a store of text, and keeps its settledness beside them", () => {
  const { storage } = keptTab();
  const replies = draftStore("reply", REPLY_DRAFTS, storage);
  replies.signedIn("alice");
  replies.set("ask-1", { text: "Ship it on Friday", writtenSettled: true });
  const asText = createDraftStore("reply", storage);
  asText.signedIn("alice");
  const reloaded = draftStore("reply", REPLY_DRAFTS, storage);
  reloaded.signedIn("alice");
  expect({
    entry: JSON.parse(storage.getItem("dispatch.draft:reply:ask-1") ?? "null"),
    readAsText: asText.read("ask-1"),
    reloaded: reloaded.read("ask-1"),
  }).toEqual({
    entry: { login: "alice", text: "Ship it on Friday", version: 1, writtenSettled: true },
    readAsText: "Ship it on Friday",
    reloaded: { text: "Ship it on Friday", writtenSettled: true },
  });
});

test("a sign-out forgets the person's drafts in the page and in the tab, keeps another person's, and a lapse keeps them", () => {
  const { storage } = keptTab();
  const store = createDraftStore("answer", storage);
  store.signedIn("alice");
  store.set("ask-1", "My answer");
  store.signedIn(undefined);
  const lapsed = { kept: storage.getItem(entry("ask-1")) !== null, read: store.read("ask-1") };
  store.signedOut("alice");
  const signedOut = { kept: storage.getItem(entry("ask-1")), read: store.read("ask-1") };
  store.set("ask-1", "My answer, handed over as the field went");
  const handedOver = { kept: storage.getItem(entry("ask-1")), read: store.read("ask-1") };
  store.signedIn("alice");
  const signedInAgain = store.read("ask-1");

  const before = createDraftStore("answer", storage);
  before.signedIn("alice");
  before.set("ask-2", "My other answer");
  const loaded = createDraftStore("answer", storage);
  loaded.signedOut("alice");
  const loadedKept = storage.getItem(entry("ask-2"));
  loaded.signedIn("alice");

  const bobsTab = keptTab();
  const bobs = createDraftStore("answer", bobsTab.storage);
  bobs.signedIn("bob");
  bobs.set("ask-3", "Bob's answer");
  bobs.signedOut("alice");
  expect({
    bob: { kept: bobsTab.storage.getItem(entry("ask-3")) !== null, read: bobs.read("ask-3") },
    handedOver,
    lapsed,
    loaded: { kept: loadedKept, read: loaded.read("ask-2") },
    signedInAgain,
    signedOut,
  }).toEqual({
    bob: { kept: true, read: "Bob's answer" },
    handedOver: { kept: null, read: "" },
    lapsed: { kept: true, read: "My answer" },
    loaded: { kept: null, read: "" },
    signedInAgain: "",
    signedOut: { kept: null, read: "" },
  });
});

test("with nobody signed in yet, a draft stays in the page and nothing is kept in the tab", () => {
  const { storage } = keptTab();
  const store = createDraftStore("answer", storage);
  store.set("ask-1", "My answer");
  expect({ kept: storage.length, read: store.read("ask-1") }).toEqual({
    kept: 0,
    read: "My answer",
  });
});

test("a draft past the bound of one draft stays in the page, is not kept, and the page says so", () => {
  const { storage } = keptTab();
  const store = createDraftStore("answer", storage);
  store.signedIn("alice");
  render(createElement(DraftsNotKept));
  act(() => store.set("ask-1", "Short"));
  act(() => store.set("ask-1", "x".repeat(DRAFT_KEPT_UNITS + 1)));
  const past = {
    kept: storage.getItem(entry("ask-1")),
    read: store.read("ask-1").length,
    said: notKeptWords(),
  };
  act(() => store.set("ask-1", "x".repeat(DRAFT_KEPT_UNITS)));
  expect({
    at: { kept: storage.getItem(entry("ask-1")) !== null, said: notKeptWords() },
    past,
  }).toEqual({
    at: { kept: true, said: "(nothing said)" },
    past: {
      kept: null,
      read: DRAFT_KEPT_UNITS + 1,
      said: "A draft you have not sent is longer than 65,536 characters, the most this tab keeps of one draft for a reload, so it is lost if the page reloads. It stays while the page is open.",
    },
  });
});

test("a draft that would take its store past its bound is not kept, the page says so, and it is kept once there is room", () => {
  const { storage } = keptTab();
  const store = createDraftStore("answer", storage);
  store.signedIn("alice");
  render(createElement(DraftsNotKept));
  const drafts = STORE_KEPT_UNITS / DRAFT_KEPT_UNITS;
  act(() => {
    for (let index = 0; index <= drafts; index += 1) {
      store.set(`ask-${index}`, String(index).repeat(DRAFT_KEPT_UNITS));
    }
  });
  const full = {
    kept: Array.from({ length: drafts + 1 }, (_, index) => storage.getItem(entry(`ask-${index}`)))
      .map((kept) => kept !== null)
      .join(" "),
    said: notKeptWords(),
  };
  act(() => store.set("ask-0", ""));
  expect({
    full,
    room: {
      kept: storage.getItem(entry(`ask-${drafts}`)) !== null,
      read: store.read(`ask-${drafts}`).length,
      said: notKeptWords(),
    },
  }).toEqual({
    full: {
      kept: "true true true true false",
      said: "This tab keeps at most 262,144 characters of drafts of one kind for a reload and holds that many already, so a newer draft you have not sent is lost if the page reloads. It stays while the page is open; send or discard an older draft and it is kept.",
    },
    room: { kept: true, read: DRAFT_KEPT_UNITS, said: "(nothing said)" },
  });
});

test("freeing draft space does not promise to save a draft at another reader's address", () => {
  const { storage } = keptTab();
  const store = createDraftStore("answer", storage);
  const key = "shared-ask";
  store.signedIn("alice");
  store.set(key, "Alice's saved answer");
  const original = storage.getItem(entry(key));

  store.signedIn("bob");
  for (let index = 0; index < STORE_KEPT_UNITS / DRAFT_KEPT_UNITS; index += 1) {
    store.set(`ask-${index}`, "x".repeat(DRAFT_KEPT_UNITS));
  }
  render(createElement(DraftsNotKept));
  act(() => store.set(key, "Bob's answer"));
  expect(notKeptWords()).toContain("This draft could not be saved in this tab.");
  act(() => store.set("ask-0", ""));

  expect(storage.getItem(entry(key))).toBe(original);
  expect(store.read(key)).toBe("Bob's answer");
  expect(notKeptWords()).toContain("This draft could not be saved in this tab.");
});

test("a storage that refuses the write keeps the draft in the page, and the page says so", () => {
  const store = createDraftStore("answer", storageWithRoomFor(0));
  store.signedIn("alice");
  render(createElement(DraftsNotKept));
  act(() => store.set("ask-1", "My answer"));
  const refused = { read: store.read("ask-1"), said: notKeptWords() };
  act(() => store.set("ask-1", ""));
  expect({ dropped: notKeptWords(), refused }).toEqual({
    dropped: "(nothing said)",
    refused: {
      read: "My answer",
      said: "This browser refused to keep a draft you have not sent (its storage for this tab is full, or turned off), so the draft is lost if the page reloads. It stays while the page is open.",
    },
  });
});
