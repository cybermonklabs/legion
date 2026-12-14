export type Period = (() => number) & {
  readonly periodName: string;
  readonly defaultMs: number;
  readonly reached: (elapsed: number) => boolean;
  readonly exceeded: (elapsed: number) => boolean;
};

export type Schedule = (() => readonly number[]) & {
  readonly periodName: string;
  readonly defaults: readonly number[];
};

type Definition =
  | { readonly name: string; readonly kind: "period"; readonly defaultValue: number }
  | { readonly name: string; readonly kind: "schedule"; readonly defaultValue: readonly number[] };

type Entry =
  | {
      readonly definition: Extract<Definition, { kind: "period" }>;
      readonly inertOnRealClock: boolean;
      override?: number;
    }
  | {
      readonly definition: Extract<Definition, { kind: "schedule" }>;
      override?: readonly number[];
    };

const entries = new Map<string, Entry>();
// Past a unit test's deadline but below setTimeout's maximum delay.
const INERT_MS = 100_000_000;
let periodsAreInert: (() => boolean) | undefined;

function register(entry: Entry): void {
  const { name } = entry.definition;
  if (entries.has(name)) throw new Error(`Period already registered: ${name}`);
  entries.set(name, entry);
}

export function definePeriod(
  name: string,
  defaultMs: number,
  // Only periods that compare elapsed time without arming a timer may opt out.
  options?: { readonly inertOnRealClock?: boolean }
): Period {
  const entry: Extract<Entry, { definition: { kind: "period" } }> = {
    definition: Object.freeze({ name, kind: "period", defaultValue: defaultMs }),
    inertOnRealClock: options?.inertOnRealClock !== false,
  };
  register(entry);
  const read = () =>
    entry.override ??
    (entry.inertOnRealClock && periodsAreInert?.() ? Math.max(defaultMs, INERT_MS) : defaultMs);
  return Object.freeze(
    Object.assign(read, {
      periodName: name,
      defaultMs,
      reached: (elapsed: number) => elapsed >= read(),
      exceeded: (elapsed: number) => elapsed > read(),
    })
  );
}

export function defineSchedule(name: string, defaults: readonly number[]): Schedule {
  const values = Object.freeze([...defaults]);
  let inertValues: readonly number[] | undefined;
  const entry: Extract<Entry, { definition: { kind: "schedule" } }> = {
    definition: Object.freeze({ name, kind: "schedule", defaultValue: values }),
  };
  register(entry);
  const read = () => {
    if (entry.override !== undefined) return entry.override;
    if (!periodsAreInert?.()) return values;
    inertValues ??= Object.freeze(values.map((ms) => ms + INERT_MS));
    return inertValues;
  };
  return Object.freeze(Object.assign(read, { periodName: name, defaults: values }));
}

export function holdPeriodsInertForTests(isInert: () => boolean): void {
  periodsAreInert = isInert;
}

export function isPeriodInert(period: Period): boolean {
  if (!periodsAreInert?.()) return false;
  const entry = entries.get(period.periodName);
  return (
    entry !== undefined &&
    "inertOnRealClock" in entry &&
    entry.inertOnRealClock &&
    entry.override === undefined
  );
}

export function setPeriodForTests(name: string, value: number | readonly number[]): void {
  const entry = entries.get(name);
  if (entry === undefined) throw new Error(`Unknown period: ${name}`);
  // Narrow on the definition and on the value before assigning the override.
  if (entry.definition.kind === "period" ? typeof value !== "number" : !Array.isArray(value)) {
    throw new TypeError(`Expected a ${entry.definition.kind} override for ${name}`);
  }
  entry.override = typeof value === "number" ? value : Object.freeze([...value]);
}

export function resetPeriodsForTests(): void {
  for (const entry of entries.values()) delete entry.override;
}

export function definedPeriods(): readonly Definition[] {
  return Array.from(entries.values(), (entry) => entry.definition);
}
