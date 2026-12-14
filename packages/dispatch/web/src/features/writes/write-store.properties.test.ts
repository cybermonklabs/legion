import { afterEach, expect, jest, spyOn, test } from "bun:test";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import { QueryClient } from "@tanstack/react-query";
import * as fc from "fast-check";

import { settle } from "../../__tests__/fake-clock";
import { keptTab, keyMinted, memoryFiles, UnloadTarget } from "../../__tests__/kept-sends-harness";
import { ApiError, api, NetworkError, type WriteBounds, type WriteRequest } from "../../api/client";
import { isConflict } from "./conflicts";
import type { KeptFiles } from "./kept-files";
import { FIRST_BACKOFF_MS, SEND_DEADLINE_MS, SendStoppedError } from "./keyed-write";
import { KEPT_SEND_RESUME_MS, type KeptWrite, keptSlot, WriteStorage } from "./write-storage";
import { defineWriteKind, isLive, type Write, Writes } from "./write-store";

const SEED = 0x7698;
const RUNS = 1_000;
const modes = [
  "indicator",
  "inline",
  "composer",
  "quiet",
  "upload",
  "removable",
  "outdates",
  "field",
] as const;
type Mode = (typeof modes)[number];
type StorageMode = "normal" | "quota" | "absent" | "file-refused";
type Login = "alice" | "bob";
const outcomes = [
  "committed",
  "unchanged",
  "relayed",
  "refused",
  "answer_lost",
  "conflict",
] as const;
type Outcome = (typeof outcomes)[number];
type Decision = Exclude<Outcome, "answer_lost">;

const numberDetail = (value: unknown): value is number => typeof value === "number";
const ordinary = defineWriteKind<number>({ kept: numberDetail, name: "property-write" });
const removable = defineWriteKind<number>({ kept: numberDetail, name: "property-removable" });
const missingKind = "property-removable-not-in-this-build";
const outdating = defineWriteKind<number>({
  kept: numberDetail,
  name: "property-outdates",
  outdates: (newer, earlier) => newer.target === earlier.target && newer.detail > earlier.detail,
});
const file = new File(["property upload"], "test.txt");
const label = (id: number) => `Press ${id}`;

interface Press {
  readonly id: number;
  readonly login: Login;
  readonly mode: Mode;
  readonly pageGen: number;
  /** Made again by a Retry from Pending changes: no surface awaits it any more. */
  storeOwned?: boolean;
  discarded?: string;
}

interface Model {
  missingKind: boolean;
  login: Login | undefined;
  lastLogin: Login;
  presses: Map<number, Press>;
}

interface Attempt {
  readonly key: string;
  readonly login: string | undefined;
  readonly currentLogin: Login | undefined;
  readonly pageGen: number;
  readonly pressId: number;
  readonly path: string;
  readonly mark: number | undefined;
}

interface Pending {
  readonly attempt: Attempt;
  readonly resolve: (answer: unknown) => void;
  readonly reject: (error: Error) => void;
}

function increment<K>(counts: Map<K, number>, key: K): void {
  counts.set(key, (counts.get(key) ?? 0) + 1);
}

function disconnected(path: string): NetworkError {
  return new NetworkError(path, new TypeError("Connection closed"));
}

class Server {
  readonly attempts: Attempt[] = [];
  readonly pending = new Map<number, Pending>();
  readonly decisionsByKey = new Map<string, Decision>();
  readonly landingsByKey = new Map<string, number>();
  readonly effectsByPress = new Map<number, number>();
  readonly landedPresses = new Set<number>();
  readonly receipts: number[] = [];
  readonly lostKeys = new Set<string>();
  readonly lostPresses = new Set<number>();
  readonly marks = new Map<string, number>();
  sameLoginReplays = 0;

  send<T>(
    request: WriteRequest<T>,
    bounds: WriteBounds,
    currentLogin: Login | undefined,
    pageGen: number
  ): Promise<T> {
    const { body, path } = request;
    const json = body instanceof FormData ? undefined : body;
    const pressId =
      body instanceof FormData
        ? Number(body.get("pressId"))
        : json !== null && typeof json === "object" && "pressId" in json
          ? json.pressId
          : undefined;
    if (typeof pressId !== "number" || !(pressId > 0)) throw new Error("Missing pressId");
    const mark =
      json !== null && typeof json === "object" && "mark" in json && typeof json.mark === "number"
        ? json.mark
        : undefined;
    const attempt: Attempt = {
      currentLogin,
      key: bounds.key,
      login: bounds.login,
      mark,
      pageGen,
      path,
      pressId,
    };
    this.attempts.push(attempt);
    bounds.sent?.(request);
    const pending = { attempt, ...Promise.withResolvers<unknown>() };
    if (attempt.login !== currentLogin || currentLogin === undefined) {
      pending.reject(new ApiError(409, { code: "LOGIN_CHANGED" }));
    } else {
      const decided = this.decisionsByKey.get(attempt.key);
      if (decided === undefined) {
        this.pending.set(pressId, pending);
      } else {
        if (this.lostKeys.has(attempt.key)) this.sameLoginReplays += 1;
        this.answer(pending, decided);
      }
    }
    return pending.promise as Promise<T>;
  }

  deliver({ attempt, resolve, reject }: Pending, outcome: Outcome): void {
    const { key, login, mark, path, pressId } = attempt;
    this.pending.delete(pressId);
    const decision = outcome === "answer_lost" ? "committed" : outcome;
    this.decisionsByKey.set(key, decision);
    if (decision !== "refused" && decision !== "conflict") {
      increment(this.landingsByKey, key);
      this.landedPresses.add(pressId);
      if (decision !== "unchanged") {
        if (mark === undefined) {
          increment(this.effectsByPress, pressId);
        } else {
          const target = `${login}:${path}`;
          if (mark > (this.marks.get(target) ?? 0)) {
            this.marks.set(target, mark);
            increment(this.effectsByPress, pressId);
          }
        }
      }
    }
    if (outcome === "answer_lost") {
      this.lostKeys.add(key);
      this.lostPresses.add(pressId);
      reject(disconnected(path));
    } else {
      this.answer({ attempt, reject, resolve }, decision);
    }
  }

  private answer({ attempt, resolve, reject }: Pending, decision: Decision): void {
    switch (decision) {
      case "refused":
        reject(new ApiError(403, { code: "FORBIDDEN" }));
        return;
      case "conflict":
        reject(new ApiError(409, { code: "PRIORITY_CHANGED" }));
        return;
      case "relayed":
        reject(new ApiError(409, { code: "KEY_COMMITTED" }));
        break;
      case "committed":
      case "unchanged":
        resolve({ decision });
        break;
    }
    this.receipts.push(attempt.pressId);
  }

  disconnect(pending: Pending, reason: Error = disconnected(pending.attempt.path)): void {
    this.pending.delete(pending.attempt.pressId);
    pending.reject(reason);
  }
}

interface Page {
  readonly writes: Writes;
  readonly kept: WriteStorage;
  readonly client: QueryClient;
  readonly unload: UnloadTarget;
}

class Tab {
  readonly server = new Server();
  readonly backing = keptTab().storage;
  readonly files = memoryFiles();
  readonly pages: Page[] = [];
  pageGen = 0;
  storageMode: StorageMode = "normal";
  login: Login | undefined = "alice";
  page = this.open();

  private open(): Page {
    const { pageGen } = this;
    const current = () => this.pageGen === pageGen;
    const backing = this.backing;
    const storage: Storage = {
      clear: () => {
        if (current()) backing.clear();
      },
      getItem: (name) => (current() ? backing.getItem(name) : null),
      key: (index) => (current() ? backing.key(index) : null),
      get length() {
        return current() ? backing.length : 0;
      },
      removeItem: (name) => {
        if (current()) backing.removeItem(name);
      },
      // An open page captured its Storage object. The next page gets undefined in absent mode.
      setItem: (name, value) => {
        if (!current()) return;
        if (this.storageMode === "quota" || this.storageMode === "absent") {
          throw new DOMException("Storage refused the write", "QuotaExceededError");
        }
        backing.setItem(name, value);
      },
    };
    const files: KeptFiles = {
      delete: async (key) => {
        if (current()) await this.files.delete(key);
      },
      get: (key) => (current() ? this.files.get(key) : Promise.resolve(undefined)),
      keepOnly: async (login) => {
        if (current()) await this.files.keepOnly(login);
      },
      put: (key, login, value) =>
        current() && this.storageMode !== "file-refused"
          ? this.files.put(key, login, value)
          : Promise.resolve(false),
    };
    const unload = new UnloadTarget();
    const kept = new WriteStorage(this.storageMode === "absent" ? undefined : storage, unload);
    const client = new QueryClient({
      defaultOptions: { queries: { gcTime: Infinity, retry: false } },
    });
    const writes = new Writes(client, kept, files);
    const page = { client, kept, unload, writes };
    this.pages.push(page);
    if (this.login !== undefined) {
      client.setQueryData(["whoami"], { login: this.login });
      // Resume with the login of the new page, before sign-in can sweep the old login's entries.
      writes.resume(this.login);
    } else {
      writes.signedIn(undefined);
    }
    return page;
  }

  entries(): KeptWrite[] {
    const entries: KeptWrite[] = [];
    for (let index = 0; index < this.backing.length; index += 1) {
      const name = this.backing.key(index);
      if (name === null) continue;
      const raw = this.backing.getItem(name);
      if (raw !== null) entries.push(JSON.parse(raw) as KeptWrite);
    }
    return entries;
  }

  row(pressId: number): Write | undefined {
    return this.page.writes.rows().find((row) => row.detail === pressId);
  }

  async reload(login: Login | undefined, missing: boolean, interrupted: boolean): Promise<void> {
    await this.detach();
    if (interrupted) jest.advanceTimersByTime(KEPT_SEND_RESUME_MS + 1);
    for (const entry of this.entries()) {
      if (entry.kind !== removable.name && entry.kind !== missingKind) continue;
      // The registry is shared by this test process. Change only what the new build reads as
      // the removable kind's name, leaving the rest of the saved record and its key intact.
      this.backing.setItem(
        keptSlot(entry.key),
        JSON.stringify({
          ...entry,
          kind: missing ? missingKind : removable.name,
        })
      );
    }
    this.login = login;
    this.page = this.open();
  }

  signedIn(login: Login | undefined): void {
    this.login = login;
    const { client, writes } = this.page;
    if (login === undefined) {
      client.removeQueries({ queryKey: ["whoami"] });
    } else {
      client.setQueryData(["whoami"], { login });
      writes.resume(login);
    }
    writes.signedIn(login);
    for (const pending of this.server.pending.values()) {
      if (pending.attempt.login !== login) this.server.disconnect(pending);
    }
  }

  private disconnect(): void {
    for (const pending of this.server.pending.values()) this.server.disconnect(pending);
  }

  private async detach(): Promise<void> {
    this.pageGen += 1;
    // Quiesce the old attempt loops, including those in backoff. Old storage and file callbacks
    // can no longer touch the backing data, and no new page starts until those loops stop.
    this.page.writes.signedIn(undefined);
    this.disconnect();
    await settle();
  }

  async close(): Promise<void> {
    await this.detach();
    for (const { writes, kept, client } of this.pages) {
      writes.clear();
      kept.retire();
      client.clear();
    }
    this.backing.clear();
    await this.files.keepOnly(undefined);
    await settle();
  }
}

interface Counts {
  inlineStops: number;
  indicatorStops: number;
  cancelledReloads: number;
  confirmedReloads: number;
  sameLoginReplays: number;
}

interface Run {
  readonly tab: Tab;
  readonly counts: Counts;
  readonly assert: (model: Model, tab: Tab) => void;
  receiptsSeen: number;
}

const pressMode = fc.constantFrom(...modes);
const pickIndex = fc.nat(3);
const actions = fc.oneof(
  {
    weight: 6,
    arbitrary: fc.record({
      type: fc.constant("PressWrite"),
      mode: pressMode,
      oldQuietKey: fc.boolean(),
    }),
  },
  {
    weight: 4,
    arbitrary: fc.record({
      type: fc.constant("DeliverOutcome"),
      outcome: fc.constantFrom(...outcomes),
      pick: pickIndex,
    }),
  },
  {
    weight: 3,
    arbitrary: fc.record({
      type: fc.constant("StopTrying"),
      answerLost: fc.boolean(),
      mode: fc.constantFrom(
        "inline",
        "indicator",
        "outdates",
        "composer",
        "upload",
        "field",
        "removable"
      ),
      pick: pickIndex,
    }),
  },
  fc.record({ type: fc.constant("CloseSurface"), pick: pickIndex }),
  fc.record({
    type: fc.constant("ToggleStorageRefusal"),
    mode: fc.constantFrom<StorageMode>("normal", "quota", "absent", "file-refused"),
  }),
  fc.record({ type: fc.constant("CancelReloadAtWarning"), pick: pickIndex }),
  {
    weight: 3,
    arbitrary: fc.record({
      type: fc.constant("ConfirmReload"),
      build: fc.constantFrom("same", "missing-kind"),
      otherLogin: fc.boolean(),
      interrupted: fc.boolean(),
    }),
  },
  fc.record({
    type: fc.constant("SignInChange"),
    change: fc.constantFrom("lapse", "same", "other", "login_changed"),
    pick: pickIndex,
  }),
  fc.record({ type: fc.constant("SignOut"), via: fc.constantFrom("clear", "dropLogin") }),
  fc.record({
    type: fc.constant("DiscardWrite"),
    pick: pickIndex,
    candidate: fc.constantFrom("refused", "unsent", "unreadable", "in-flight"),
  }),
  { weight: 3, arbitrary: fc.record({ type: fc.constant("RetryWrite"), pick: pickIndex }) },
  fc.record({ type: fc.constant("SupersedeComposer"), pick: pickIndex }),
  fc.record({ type: fc.constant("SettleConflict"), pick: pickIndex }),
  fc.record({ type: fc.constant("AdvanceRetryClock") })
);
type Action = typeof actions extends fc.Arbitrary<infer Value> ? Value : never;

function pick<T>(items: readonly T[], index: number): T | undefined {
  return items[index % items.length];
}

function discard(model: Model, id: number, reason: string): void {
  const press = model.presses.get(id);
  if (press !== undefined) press.discarded ??= reason;
}

function pressWrite(model: Model, tab: Tab, mode: Mode, oldQuietKey = false): number {
  const login = model.login;
  if (login === undefined) throw new Error("A signed-out person cannot press a write");
  const id = model.presses.size + 1;
  const upload = mode === "upload";
  const quiet = mode === "quiet";
  const body = upload ? new FormData() : { pressId: id, ...(quiet && { mark: id }) };
  if (body instanceof FormData) {
    body.set("pressId", String(id));
    body.set("file", file);
  }
  const writes = tab.page.writes;
  const olderPicks =
    mode === "field"
      ? writes
          .rows()
          .filter((row) => row.target === "field" && row.status === "queued" && !row.sent)
      : [];
  const key =
    quiet && oldQuietKey
      ? `${keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS + 1).slice(0, -8)}${id.toString(16).padStart(8, "0")}`
      : undefined;
  model.presses.set(id, { id, login, mode, pageGen: tab.pageGen });
  void writes
    .run({
      detail: id,
      file: upload ? file : undefined,
      inline: mode === "inline",
      key,
      kind:
        mode === "removable"
          ? removable
          : mode === "outdates" || mode === "field"
            ? outdating
            : ordinary,
      label: label(id),
      presentation: quiet
        ? "quiet"
        : mode === "inline" || mode === "composer"
          ? "composer"
          : "indicator",
      request: {
        body,
        method: upload ? "POST" : "PATCH",
        path: quiet ? "/read-mark" : upload ? "/upload" : "/change",
      },
      target: mode === "field" || mode === "outdates" ? mode : undefined,
    })
    .catch(() => {});
  // The field picker sends the newest pick and discards older unsent picks on that line.
  for (const older of olderPicks) {
    discard(model, Number(older.detail), "newer unsent field pick");
    expect(writes.discard(older.id)).toBe(true);
  }
  return id;
}

function stopped(row: Write): boolean {
  return row.status === "refused" && row.refusal.constructor === SendStoppedError;
}

function assertStopped(row: Write | undefined, pressId: number): void {
  const shown = row?.status === "refused" && !row.claimed && stopped(row);
  expect(shown, `${label(pressId)} stays visible on Pending changes after Stop trying`).toBe(true);
}

async function execute(model: Model, run: Run, action: Action): Promise<void> {
  const { counts, tab } = run;
  const { page, server } = tab;
  const { writes } = page;
  const rows = writes.rows();
  const otherLogin = model.lastLogin === "alice" ? "bob" : "alice";
  switch (action.type) {
    case "PressWrite":
      pressWrite(model, tab, action.mode, action.oldQuietKey);
      break;
    case "DeliverOutcome": {
      const pending = pick([...server.pending.values()], action.pick);
      if (pending === undefined) break;
      const id = pending.attempt.pressId;
      const press = model.presses.get(id);
      // Only a surface that still awaits its own press shows an inline refusal and ends the
      // write there; one a Retry from Pending changes made again stays with its refusal.
      if (
        (action.outcome === "refused" || action.outcome === "conflict") &&
        (press?.mode === "quiet" ||
          (press?.mode === "inline" && press.pageGen === tab.pageGen && !press.storeOwned))
      ) {
        discard(model, id, "Dispatch refused an inline or quiet write");
      }
      server.deliver(pending, action.outcome);
      break;
    }
    case "StopTrying": {
      const pending = pick(
        [...server.pending.values()].filter(
          ({ attempt }) => model.presses.get(attempt.pressId)?.mode === action.mode
        ),
        action.pick
      );
      if (pending === undefined) break;
      const id = pending.attempt.pressId;
      jest.advanceTimersByTime(SEND_DEADLINE_MS + 1);
      await settle();
      expect(writes.stop(tab.row(id)?.id ?? 0)).toBe(true);
      if (action.mode === "inline") counts.inlineStops += 1;
      if (action.mode === "indicator") counts.indicatorStops += 1;
      if (action.answerLost) server.deliver(pending, "answer_lost");
      else server.disconnect(pending);
      await settle();
      run.assert(model, tab);
      assertStopped(tab.row(id), id);
      break;
    }
    case "CloseSurface": {
      const row = pick(
        rows.filter((candidate) => candidate.presentation === "composer" && stopped(candidate)),
        action.pick
      );
      if (row === undefined) break;
      writes.unclaim(row.id);
      assertStopped(tab.row(Number(row.detail)), Number(row.detail));
      break;
    }
    case "ToggleStorageRefusal":
      tab.storageMode = action.mode;
      break;
    case "CancelReloadAtWarning": {
      const row = pick(
        rows.filter((candidate) => candidate.storageRefused || stopped(candidate)),
        action.pick
      );
      if (row === undefined) break;
      expect(page.unload.asks(), `${row.label} must warn before reloading`).toBe(true);
      expect(tab.row(Number(row.detail))).toBe(row);
      counts.cancelledReloads += 1;
      break;
    }
    case "ConfirmReload": {
      const kept = new Set(tab.entries().map((entry) => entry.detail));
      const login = action.otherLogin ? otherLogin : model.login;
      if (rows.some((row) => row.storageRefused || stopped(row)))
        expect(page.unload.asks()).toBe(true);
      // Past the storage-refused warning a reload loses only the writes storage refused: a kept
      // write leaves storage only when it lands or ends, so any other press must still be there.
      for (const press of model.presses.values()) {
        if (login !== undefined && press.login !== login) discard(model, press.id, "other login");
        else if (!kept.has(press.id) && tab.row(press.id)?.storageRefused === true)
          discard(model, press.id, "confirmed reload past the storage-refused warning");
      }
      model.login = login;
      if (login !== undefined) model.lastLogin = login;
      model.missingKind = action.build === "missing-kind";
      await tab.reload(login, model.missingKind, action.interrupted);
      counts.confirmedReloads += 1;
      break;
    }
    case "SignInChange": {
      if (action.change === "login_changed") {
        const pending = pick([...server.pending.values()], action.pick);
        if (pending === undefined) break;
        for (const press of model.presses.values()) {
          if (press.login === pending.attempt.login) discard(model, press.id, "409 LOGIN_CHANGED");
        }
        server.disconnect(pending, new ApiError(409, { code: "LOGIN_CHANGED" }));
        await settle();
        tab.signedIn(undefined);
        model.login = undefined;
      } else {
        const login =
          action.change === "lapse"
            ? undefined
            : action.change === "same"
              ? model.lastLogin
              : otherLogin;
        if (login !== undefined) {
          for (const press of model.presses.values()) {
            if (press.login !== login) discard(model, press.id, "other login");
          }
          model.lastLogin = login;
        }
        tab.signedIn(login);
        model.login = login;
      }
      break;
    }
    case "SignOut":
      for (const press of model.presses.values()) {
        if (action.via === "clear" || press.login === model.lastLogin)
          discard(model, press.id, "sign-out");
      }
      if (action.via === "clear") writes.clear();
      else writes.dropLogin(model.lastLogin);
      tab.signedIn(undefined);
      model.login = undefined;
      break;
    case "DiscardWrite": {
      if (action.candidate === "unreadable") {
        const unread = pick(writes.unreadable(), action.pick);
        if (unread === undefined) break;
        const entry = tab.entries().find(({ key }) => key === unread.key);
        if (entry !== undefined)
          discard(model, Number(entry.detail), "Discard of unreadable write");
        expect(writes.discardUnreadable(unread.storageKey)).toBe(true);
      } else {
        const row = pick(
          rows.filter((candidate) => {
            if (action.candidate === "refused") return candidate.status === "refused";
            if (action.candidate === "unsent")
              return candidate.status === "queued" && !candidate.sent;
            return isLive(candidate) && candidate.sent;
          }),
          action.pick
        );
        if (row === undefined) break;
        const allowed = action.candidate !== "in-flight";
        if (allowed) discard(model, Number(row.detail), "Discard");
        expect(writes.discard(row.id)).toBe(allowed);
      }
      break;
    }
    case "RetryWrite": {
      const row = pick(
        rows.filter(
          (candidate) => candidate.status === "refused" && !isConflict(candidate.refusal)
        ),
        action.pick
      );
      if (row === undefined) break;
      const retried = model.presses.get(Number(row.detail));
      if (retried !== undefined) retried.storeOwned = true;
      writes.retry(row.id);
      await settle();
      // Dispatch is reachable again. A repeat gets the saved decision; if Retry sent a new
      // key by mistake the server receives a fresh request and can commit it again.
      const id = Number(row.detail);
      const pending = server.pending.get(id);
      if (pending !== undefined && server.lostPresses.has(id)) server.deliver(pending, "committed");
      break;
    }
    case "SupersedeComposer": {
      const row = pick(
        rows.filter(
          (candidate) =>
            candidate.status === "refused" &&
            model.presses.get(Number(candidate.detail))?.mode === "composer"
        ),
        action.pick
      );
      if (row === undefined) break;
      discard(model, Number(row.detail), "newer composer press");
      expect(writes.supersede(row.id)).toBe(true);
      pressWrite(model, tab, "composer");
      break;
    }
    case "SettleConflict": {
      const row = pick(
        rows.filter((candidate) => candidate.status === "refused" && isConflict(candidate.refusal)),
        action.pick
      );
      if (row?.status !== "refused") break;
      if (!row.claimed) expect(writes.claim(row.id)).toBe(true);
      discard(model, Number(row.detail), "settled conflict");
      expect(writes.settle(row.id)).toBe(true);
      break;
    }
    case "AdvanceRetryClock":
      jest.advanceTimersByTime(FIRST_BACKOFF_MS + 1);
      break;
  }
}

class Command implements fc.AsyncCommand<Model, Run> {
  constructor(readonly action: Action) {}

  check(model: Readonly<Model>): boolean {
    switch (this.action.type) {
      case "PressWrite":
        return (
          model.login !== undefined && !(model.missingKind && this.action.mode === "removable")
        );
      case "SupersedeComposer":
        return model.login !== undefined && model.presses.size > 0;
      case "SignInChange":
      case "SignOut":
      case "ToggleStorageRefusal":
      case "ConfirmReload":
        return true;
      default:
        return model.presses.size > 0;
    }
  }

  async run(model: Model, run: Run): Promise<void> {
    await execute(model, run, this.action);
    await settle();
    const { tab } = run;
    for (; run.receiptsSeen < tab.server.receipts.length; run.receiptsSeen += 1) {
      const newer = model.presses.get(tab.server.receipts[run.receiptsSeen] ?? 0);
      if (newer?.mode !== "outdates" && newer?.mode !== "field") continue;
      for (const older of model.presses.values()) {
        if (older.login !== newer.login || older.mode !== newer.mode || older.id >= newer.id)
          continue;
        const row = tab.row(older.id);
        if (row?.status === "refused" && row.refusal instanceof SendStoppedError) {
          discard(model, older.id, "newer write landed and carries it");
        }
      }
    }
    run.assert(model, tab);
  }

  toString(): string {
    const { type, ...args } = this.action;
    return `${type}(${Object.values(args).join(", ")})`;
  }
}

const commands = fc.commands([actions.map((action) => new Command(action))], {
  maxCommands: 20,
  size: "large",
});

function retained(model: Model, tab: Tab): void {
  const entries = tab.entries();
  for (const press of model.presses.values()) {
    if (
      press.login !== model.login ||
      press.discarded !== undefined ||
      tab.server.landedPresses.has(press.id)
    )
      continue;
    const write = tab.row(press.id);
    const kept = entries.some((entry) => entry.detail === press.id && entry.login === press.login);
    expect(
      (write !== undefined && (isLive(write) || write.storageRefused)) || kept,
      `${label(press.id)} (${press.mode}) must be out, kept (including unreadable), or shown as not kept`
    ).toBe(true);
  }
}

function atMostOnce(_model: Model, tab: Tab): void {
  for (const [key, count] of tab.server.landingsByKey)
    expect(count, `landings under key ${key}`).toBeLessThanOrEqual(1);
  for (const [id, count] of tab.server.effectsByPress)
    expect(count, `effects of ${label(id)}`).toBeLessThanOrEqual(1);
}

function onlyCurrentLogin(model: Model, tab: Tab): void {
  for (const { login, currentLogin, pressId, pageGen } of tab.server.attempts) {
    expect(login, `transport login of ${label(pressId)} on page ${pageGen}`).toBe(currentLogin);
    expect(
      model.presses.get(pressId)?.login,
      `owner of ${label(pressId)} sent on page ${pageGen}`
    ).toBe(currentLogin);
  }
}

let activeTab: Tab | undefined;

afterEach(async () => {
  try {
    await activeTab?.close();
  } finally {
    activeTab = undefined;
    jest.restoreAllMocks();
    jest.useRealTimers();
  }
});

function property(name: string, assert: Run["assert"], needsReplay: boolean): void {
  test(name, async () => {
    jest.useFakeTimers();
    spyOn(api, "send").mockImplementation(<T>(request: WriteRequest<T>, bounds: WriteBounds) => {
      const tab = activeTab;
      if (tab === undefined) throw new Error("A disposed tab attempted to send");
      return tab.server.send(request, bounds, tab.login, tab.pageGen);
    });
    const counts: Counts = {
      cancelledReloads: 0,
      confirmedReloads: 0,
      indicatorStops: 0,
      inlineStops: 0,
      sameLoginReplays: 0,
    };
    await fc.assert(
      fc.asyncProperty(commands, async (sequence) => {
        const model: Model = {
          lastLogin: "alice",
          login: "alice",
          missingKind: false,
          presses: new Map(),
        };
        const tab = new Tab();
        activeTab = tab;
        try {
          await fc.asyncModelRun(
            () => ({ model, real: { assert, counts, receiptsSeen: 0, tab } }),
            sequence
          );
          counts.sameLoginReplays += tab.server.sameLoginReplays;
        } finally {
          await tab.close();
          activeTab = undefined;
        }
      }),
      { numRuns: RUNS, seed: SEED }
    );
    console.log(
      `${name}: seed=${SEED} runs=${RUNS} inlineStops=${counts.inlineStops} indicatorStops=${counts.indicatorStops} cancelledReloads=${counts.cancelledReloads} confirmedReloads=${counts.confirmedReloads} sameLoginReplays=${counts.sameLoginReplays}`
    );
    expect(counts.inlineStops).toBeGreaterThan(0);
    expect(counts.indicatorStops).toBeGreaterThan(0);
    expect(counts.cancelledReloads).toBeGreaterThan(0);
    expect(counts.confirmedReloads).toBeGreaterThan(0);
    if (needsReplay) expect(counts.sameLoginReplays).toBeGreaterThan(0);
  });
}

test("fast-check is a development dependency of packages/dispatch", async () => {
  const manifest = await Bun.file(`${import.meta.dir}/../../../../package.json`).json();
  const version: unknown = manifest.devDependencies?.["fast-check"];
  expect(typeof version === "string" && version.length > 0).toBe(true);
  expect(manifest.dependencies?.["fast-check"]).toBeUndefined();
});

property("Property 1: unlanded, undiscarded presses are retained", retained, false);
property("Property 2: a key lands and a press takes effect at most once", atMostOnce, true);
property("Property 3: a kept write of another login sends nothing", onlyCurrentLogin, true);
