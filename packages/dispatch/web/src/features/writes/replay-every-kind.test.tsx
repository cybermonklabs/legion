import { expect, spyOn, test } from "bun:test";
import { screen, waitFor } from "@testing-library/react";

import { wholeText } from "../../__tests__/whole-text";
import { renderApp } from "../../app-sign-out-fixture";
import { KEPT_SEND_RESUME_MS, type KeptWrite, writeStorage } from "./write-storage";
import * as writeStore from "./write-store";

// The parts of a write kind that this file reads. Each kind of WRITE_KINDS has them.
interface ContributedKind {
  readonly name: string;
  readonly kept: (value: unknown) => boolean;
  readonly resume?: (...args: never[]) => unknown;
}

// A value that a kind's `kept` accepts, found from `kept` alone, so that a new kind needs no sample
// here. `kept` reads places: the value, then each field of an object as it reads that field. Each
// place takes the values of PLAIN in turn, the last place read first, as an odometer turns. A place
// whose value `kept` looks up among literals (`shape.oneOf` of tab-storage.ts calls
// Array.prototype.includes) takes those literals too. For a `kept` that refuses every value, none.
const AN_OBJECT = Symbol("an object whose fields are read");
const PLAIN: readonly unknown[] = [undefined, null, "", 0, false, true, [], AN_OBJECT];
const TRIES = 20_000;

type Literal = string | number | boolean | null;

function isLiteral(value: unknown): value is Literal {
  return value === null || ["boolean", "number", "string"].some((type) => typeof value === type);
}

function sampleOf(kept: (value: unknown) => boolean): { readonly value: unknown } | undefined {
  const chosen = new Map<string, number>();
  const learned = new Map<string, Literal[]>();
  const fieldsOf = new WeakMap<object, Record<string, unknown>>();
  const plain = (value: unknown) =>
    typeof value === "object" && value !== null ? (fieldsOf.get(value) ?? value) : value;
  const valuesAt = (place: string): readonly unknown[] => [...PLAIN, ...(learned.get(place) ?? [])];
  let read: string[] = [];
  let last = "";
  const valueAt = (place: string): unknown => {
    // indexOf, as Array.prototype.includes is watched while `kept` runs.
    if (read.indexOf(place) === -1) read.push(place);
    last = place;
    const value = valuesAt(place)[chosen.get(place) ?? 0];
    if (Array.isArray(value)) return [];
    if (value !== AN_OBJECT) return value;
    const fields: Record<string, unknown> = {};
    const object = new Proxy(fields, {
      get: (_fields, name) => {
        if (typeof name !== "string") return undefined;
        const field = valueAt(`${place}.${name}`);
        if (field !== undefined) fields[name] = plain(field);
        return field;
      },
    });
    fieldsOf.set(object, fields);
    return object;
  };
  const includes = Array.prototype.includes;
  const lookedUp = spyOn(Array.prototype, "includes").mockImplementation(function (
    this: unknown[],
    ...args: Parameters<typeof includes>
  ) {
    const literals = learned.get(last) ?? [];
    for (const literal of this.filter(isLiteral)) {
      if (literals.indexOf(literal) === -1) literals.push(literal);
    }
    learned.set(last, literals);
    return includes.apply(this, args);
  });
  let found: { readonly value: unknown } | undefined;
  try {
    for (let tries = 0; tries < TRIES; tries++) {
      read = [];
      const value = valueAt("");
      let accepted = false;
      try {
        accepted = kept(value);
      } catch {
        // A `kept` that throws on a value refuses it.
      }
      if (accepted) {
        found = { value: plain(value) };
        break;
      }
      let place = read.length - 1;
      for (; place >= 0; place--) {
        const at = read[place] ?? "";
        const next = (chosen.get(at) ?? 0) + 1;
        if (next < valuesAt(at).length) {
          chosen.set(at, next);
          break;
        }
        chosen.delete(at);
      }
      if (place < 0) break;
    }
  } finally {
    lookedUp.mockRestore();
  }
  if (found === undefined) return undefined;
  const stored: unknown = JSON.parse(JSON.stringify([found.value]))[0];
  return kept(stored) ? { value: stored } : undefined;
}

const LOGIN = "alice";

const keyOf = (kind: string) => `replay-${kind}`;

// A write of `kind` that the tab kept over a reload. It was pressed before the store's time to send
// a kept write again on its own, so the store takes it up as stopped and sends nothing.
function keptWriteOf(kind: string, detail: unknown): KeptWrite {
  return {
    carried: null,
    detail,
    key: keyOf(kind),
    keyed: true,
    kind,
    label: `A kept write of the kind ${kind}`,
    login: LOGIN,
    made: "made",
    presentation: "indicator",
    pressedAt: Date.now() - 2 * KEPT_SEND_RESUME_MS,
    request: { method: "POST", path: `/api/v1/replay/${kind}` },
    sent: false,
    state: { status: "queued" },
    target: null,
  };
}

test("every contributed write kind is registered before a reload's kept writes resume on /inbox", async () => {
  // The app's own modules have registered the kinds by now. The index is imported here, and not
  // at the top of the file, so that each kind that only this import registers shows as late.
  const registered = spyOn(writeStore, "defineWriteKind");
  let kinds: readonly ContributedKind[] = [];
  let late: readonly string[] = [];
  try {
    ({ WRITE_KINDS: kinds } = await import("../../writes.generated"));
    late = registered.mock.calls.map(([kind]) => kind.name);
  } finally {
    registered.mockRestore();
  }
  expect(kinds.length, "the index lists no write kind").toBeGreaterThan(0);
  const names = kinds.map(({ name }) => name);
  const shared = names.filter((name, at) => names.indexOf(name) !== at);

  const samples = new Map(kinds.map((kind) => [kind.name, sampleOf(kind.kept)]));
  const planted: string[] = [];
  for (const [kind, sample] of samples) {
    if (sample === undefined) continue;
    writeStorage().keep(keptWriteOf(kind, sample.value));
    planted.push(kind);
  }
  const resumes = kinds.flatMap((kind) =>
    kind.resume === undefined ? [] : [{ name: kind.name, spy: spyOn(kind, "resume") }]
  );
  const resumed = spyOn(writeStore.Writes.prototype, "resume");
  const app = renderApp({
    at: "/inbox",
    whoAmI: async () => ({ event_head: "0", kind: "user", login: LOGIN }),
  });
  try {
    await screen.findByText(wholeText(`Signed in as ${LOGIN}`));
    await waitFor(() => expect(resumed).toHaveBeenCalledWith(LOGIN));
    const rows = writeStore.writesOf(app.queryClient).rows();
    const refusesEveryValue = names.filter((name) => samples.get(name) === undefined);
    // A kind whose own `resume` gives no attempt for its kept write lets the store forget it.
    const declined = resumes
      .filter(({ spy }) =>
        spy.mock.results.some(({ type, value }) => type === "return" && value === undefined)
      )
      .map(({ name }) => name);
    const forgotten = names.filter(
      (name) =>
        samples.get(name) !== undefined &&
        !declined.includes(name) &&
        !(
          rows.some((row) => row.kind === name && row.key === keyOf(name)) &&
          writeStorage().holds(keyOf(name))
        )
    );
    console.log(
      `write kinds read: ${kinds.length}; kept writes planted: ${planted.length}; ` +
        `kinds whose kept refuses every value: ${refusesEveryValue.join(", ") || "none"}; ` +
        `kinds whose resume declines a kept write: ${declined.join(", ") || "none"}`
    );
    expect({ forgotten, late, shared }).toEqual({ forgotten: [], late: [], shared: [] });
  } finally {
    app.teardown();
    resumed.mockRestore();
    for (const { spy } of resumes) spy.mockRestore();
  }
});
