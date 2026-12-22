import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import { createElement } from "react";

import { keptTab } from "../../__tests__/kept-sends-harness";
import { unsentDraftsOf } from "../conversation/unsent-drafts";
import { DraftsNotKept } from "./DraftsNotKept";
import { createDraftStore, DRAFT_KEPT_UNITS, draftStore, STORE_KEPT_UNITS } from "./draft-store";
import { REPLY_DRAFTS } from "./reply-drafts";

/** Where the store named `answer` keeps the draft of `key` in the tab. */
const entry = (key: string) => `dispatch.draft:answer:${key}`;

/** The shell's word on drafts the tab does not keep, or nothing while it keeps every one. */
function notKeptWords(): string {
  return screen.queryByTestId("drafts-not-kept")?.textContent ?? "(nothing said)";
}

/** A tab's storage that holds what it held and refuses every write, as a full one does. */
function refusingStorage(): Storage {
  const { storage } = keptTab();
  return {
    clear: () => storage.clear(),
    getItem: (name) => storage.getItem(name),
    key: (index) => storage.key(index),
    get length() {
      return storage.length;
    },
    removeItem: (name) => storage.removeItem(name),
    setItem: () => {
      throw new DOMException("The quota has been exceeded.", "QuotaExceededError");
    },
  };
}

// A reload loads every module again over the same tab, so a store made over the same storage is
// the store of the next page load.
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

test("the next page load takes up none of another person's drafts, and drops them from the tab", () => {
  const { storage } = keptTab();
  const before = createDraftStore("answer", storage);
  before.signedIn("alice");
  before.set("ask-1", "My answer");
  const after = createDraftStore("answer", storage);
  after.signedIn("bob");
  expect({ kept: storage.getItem(entry("ask-1")), read: after.read("ask-1") }).toEqual({
    kept: null,
    read: "",
  });
});

test("another person's sign-in forgets every draft in the tab too, and a lapse keeps them", () => {
  const { storage } = keptTab();
  const store = createDraftStore("answer", storage);
  store.signedIn("alice");
  store.set("ask-1", "My answer");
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
    afterBob: { kept: null, read: "" },
    lapsed: { kept: true, read: "My answer" },
    reloadedForAlice: "",
  });
});

// No store reads back the entries of a store name the app no longer has, so the first store to
// load drops them, whoever kept them. An entry of a store the app has is that store's own load to
// judge, so this pass leaves it, another person's included.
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

// A rolling release runs two builds at once, and a reload can get the page from either, so each
// reads the reply drafts the other kept: a build whose reply store keeps text alone keeps an
// entry of the reply's words, and this build's store reads it as a reply written while the ask
// was settled, since that build draws a reply composer only under a settled ask.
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

// The other way: the reply this build keeps is the reply's own words in the entry's text, which a
// store of text reads as the draft, and whether it was written to a settled ask is a field of its
// own beside them, which this build reads back.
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

// A sign-out that lands ends the person's session at this browser, so the next person to sign in
// here must find nothing they typed: the store forgets their drafts in the page and in the tab,
// and takes none a field hands it before the next sign-in (the shell going, its fields with it),
// so the person's own sign-in after it finds nothing either. A page that has not been told who is
// signed in yet drops what the tab kept for them; a store whose drafts are another person's keeps
// those, in the page and in the tab. A lapse is no sign-out, and keeps everything.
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

// The bound of one draft: past it the draft stays in the page, the copy the tab kept of it
// before goes, since a reload would bring back text the reader has since changed, and the shell
// says so. Back within it, the draft is kept and the word goes.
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

// The bound of one store: the draft that would take the store past it stays in the page and is
// not kept, the drafts kept before it stay kept, and the shell says so; once a kept draft leaves
// the tab, the one that waited is kept and the word goes.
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

test("a storage that refuses the write keeps the draft in the page, and the page says so", () => {
  const store = createDraftStore("answer", refusingStorage());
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

// A thread card says whether its reply composer keeps a draft, and draws every reply of its
// thread: it reads that fact alone, so a keystroke in the reply draws it again only when a draft
// starts or ends being kept.
test("a thread card's read of its kept reply draws again only when a draft is kept or let go, not at each keystroke", () => {
  const unsent = unsentDraftsOf(new QueryClient());
  const drawn: boolean[] = [];
  function Card() {
    drawn.push(unsent.useKept("reply-1"));
    return null;
  }
  render(createElement(Card));
  for (const typed of ["S", "Sh", "Shi", "Ship"]) {
    act(() => unsent.write("reply-1", { body: typed, replacement: "" }));
  }
  act(() => unsent.write("reply-1", undefined));
  expect(drawn).toEqual([false, true, false]);
});
