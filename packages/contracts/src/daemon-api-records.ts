import { existsSync, readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { z } from "zod";

export const ENTRY_FIXTURE_NAME = /^(\d{14})_([a-z0-9]+(?:-[a-z0-9]+)*)\.json$/;

const word = z.string().min(1);
const words = z.array(word);
const valuesByKeyPath = z.record(word, words);

const AnswerChange = z.strictObject({
  answer: word,
  change: z.enum(["add", "remove"]).optional(),
  noBody: z.boolean().optional(),
  addKeyPaths: words.optional(),
  removeKeyPaths: words.optional(),
  addValues: valuesByKeyPath.optional(),
  removeValues: valuesByKeyPath.optional(),
});

const RouteChange = z.strictObject({
  route: word,
  change: z.enum(["add", "remove"]).optional(),
  addFieldPaths: words.optional(),
  removeFieldPaths: words.optional(),
});

const EntryAnswerRow = z.strictObject({
  id: word,
  routes: words,
  noBody: z.boolean(),
  typedSettings: z
    .array(z.strictObject({ key: word, until: z.literal(true).optional() }))
    .optional(),
});

const EntryEnumeratedRow = z.strictObject({
  answer: word,
  keyPath: word,
  values: words,
  open: z.literal(true).optional(),
});

export const EntryFixture = z.strictObject({
  answers: z.array(AnswerChange),
  routes: z.array(RouteChange),
  answerRows: z.array(EntryAnswerRow),
  enumeratedRows: z.array(EntryEnumeratedRow),
});
export type EntryFixture = z.infer<typeof EntryFixture>;

export interface ContractShape {
  readonly contract: number;
  readonly answer: string;
  readonly noBody: boolean;
  readonly keyPaths: readonly string[];
  readonly domains: Readonly<Record<string, readonly string[]>>;
}

export interface RequestShape {
  readonly contract: number;
  readonly route: string;
  readonly fieldPaths: readonly string[];
}

export interface AnswerRow {
  readonly id: string;
  readonly routes: readonly string[];
  readonly since: number;
  readonly noBody: boolean;
  readonly typedSettings?: readonly {
    readonly key: string;
    readonly since: number;
    readonly until?: number;
  }[];
}

export interface EnumeratedFieldRow {
  readonly answer: string;
  readonly keyPath: string;
  readonly values: readonly { readonly value: string; readonly since: number }[];
  readonly openFrom?: number;
}

export interface ContractRecords {
  readonly contract: number;
  readonly records: readonly ContractShape[];
  readonly requests: readonly RequestShape[];
  readonly answers: readonly AnswerRow[];
  readonly enumeratedFields: readonly EnumeratedFieldRow[];
}

export interface NumberedEntry {
  readonly name: string;
  readonly number: number;
  readonly fixture: EntryFixture;
}

function byString(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

function sorted(list: Iterable<string>): string[] {
  return [...list].sort(byString);
}

function repeated(list: readonly string[]): string[] {
  return sorted(new Set(list.filter((item, at) => list.indexOf(item) !== at)));
}

interface AnswerRecord {
  noBody: boolean;
  keyPaths: Set<string>;
  domains: Map<string, Set<string>>;
}

export function composeEntries(
  base: ContractRecords,
  entries: readonly NumberedEntry[]
): ContractRecords[] {
  const answers = new Map<string, AnswerRecord>(
    base.records.map((record) => [
      record.answer,
      {
        noBody: record.noBody,
        keyPaths: new Set(record.keyPaths),
        domains: new Map(Object.entries(record.domains).map(([key, held]) => [key, new Set(held)])),
      },
    ])
  );
  const routes = new Map<string, Set<string>>(
    base.requests.map((request) => [request.route, new Set(request.fieldPaths)])
  );
  let answerRows: AnswerRow[] = base.answers.map((row) => ({ ...row }));
  let enumeratedRows: EnumeratedFieldRow[] = base.enumeratedFields.map((row) => ({ ...row }));
  const composed: ContractRecords[] = [];
  for (const entry of entries) {
    const refused = (operation: string): Error =>
      new Error(
        `entry ${entry.name} (contract ${entry.number}) ${operation}. A fixture applies over the entries before it in the build's order, stamped or by id: an entry that changes what another added comes after it in both orders, so give it a later id (scripts/daemon-contract-entry.sh) and write its fixture again (go test ./internal/api -update-entry=<id>)`
      );
    applyAnswers(entry, answers, refused);
    applyRoutes(entry, routes, refused);
    answerRows = withAnswerRows(entry, answerRows, refused);
    const removed = new Set(
      entry.fixture.routes.filter(({ change }) => change === "remove").map(({ route }) => route)
    );
    if (removed.size > 0) {
      answerRows = answerRows.flatMap((row) => {
        if (!row.routes.some((route) => removed.has(route))) return [row];
        const routes = row.routes.filter((route) => !removed.has(route));
        return routes.length > 0 ? [{ ...row, routes }] : [];
      });
    }
    enumeratedRows = withEnumeratedRows(entry, enumeratedRows, refused);
    composed.push({
      contract: entry.number,
      records: sorted(answers.keys()).map((answer) => {
        const record = answers.get(answer) as AnswerRecord;
        return {
          contract: entry.number,
          answer,
          noBody: record.noBody,
          keyPaths: sorted(record.keyPaths),
          domains: Object.fromEntries(
            sorted(record.domains.keys()).map((key) => [
              key,
              sorted(record.domains.get(key) as Set<string>),
            ])
          ),
        };
      }),
      requests: sorted(routes.keys()).map((route) => ({
        contract: entry.number,
        route,
        fieldPaths: sorted(routes.get(route) as Set<string>),
      })),
      answers: answerRows,
      enumeratedFields: enumeratedRows,
    });
  }
  return composed;
}

function applyAnswers(
  entry: NumberedEntry,
  answers: Map<string, AnswerRecord>,
  refused: (operation: string) => Error
): void {
  const named = entry.fixture.answers.map((change) => change.answer);
  for (const answer of repeated(named)) throw refused(`names the ${answer} answer twice`);
  for (const change of entry.fixture.answers) {
    const before = answers.get(change.answer);
    const addKeyPaths = change.addKeyPaths ?? [];
    const removeKeyPaths = change.removeKeyPaths ?? [];
    const addValues = change.addValues ?? {};
    const removeValues = change.removeValues ?? {};
    for (const keyPath of repeated([...addKeyPaths, ...removeKeyPaths])) {
      throw refused(`names \`${keyPath}\` of the ${change.answer} answer twice`);
    }
    if (change.change === "remove") {
      if (before === undefined) {
        throw refused(
          `removes the ${change.answer} answer, and the record before it holds no such answer`
        );
      }
      if (
        change.noBody !== undefined ||
        addKeyPaths.length + removeKeyPaths.length > 0 ||
        Object.keys(addValues).length + Object.keys(removeValues).length > 0
      ) {
        throw refused(`removes the ${change.answer} answer and changes it too`);
      }
      answers.delete(change.answer);
      continue;
    }
    let record: AnswerRecord;
    if (change.change === "add") {
      if (before !== undefined) {
        throw refused(
          `adds the ${change.answer} answer, and the record before it holds that answer already`
        );
      }
      if (change.noBody === undefined) {
        throw refused(`adds the ${change.answer} answer and names no noBody for it`);
      }
      if (removeKeyPaths.length > 0 || Object.keys(removeValues).length > 0) {
        throw refused(`adds the ${change.answer} answer and removes from it too`);
      }
      record = { noBody: change.noBody, keyPaths: new Set(), domains: new Map() };
    } else {
      if (before === undefined) {
        throw refused(
          `changes the ${change.answer} answer, and the record before it holds no such answer`
        );
      }
      if (change.noBody !== undefined && change.noBody === before.noBody) {
        throw refused(
          `sets noBody of the ${change.answer} answer to ${change.noBody}, and the record before it holds ${before.noBody} already`
        );
      }
      record = {
        noBody: change.noBody ?? before.noBody,
        keyPaths: new Set(before.keyPaths),
        domains: new Map([...before.domains].map(([key, held]) => [key, new Set(held)])),
      };
    }
    for (const keyPath of addKeyPaths) {
      if (before?.keyPaths.has(keyPath)) {
        throw refused(
          `adds \`${keyPath}\` to the ${change.answer} answer, and the record before it holds that key path already`
        );
      }
      record.keyPaths.add(keyPath);
    }
    for (const keyPath of removeKeyPaths) {
      if (!before?.keyPaths.has(keyPath)) {
        throw refused(
          `removes \`${keyPath}\` from the ${change.answer} answer, and the record before it holds no such key path`
        );
      }
      record.keyPaths.delete(keyPath);
    }
    for (const keyPath of sorted(Object.keys(addValues))) {
      const held = record.domains.get(keyPath) ?? new Set<string>();
      const values = addValues[keyPath] ?? [];
      for (const value of repeated(values)) {
        throw refused(`names \`${value}\` at \`${keyPath}\` of the ${change.answer} answer twice`);
      }
      for (const value of values) {
        if (before?.domains.get(keyPath)?.has(value)) {
          throw refused(
            `adds \`${value}\` at \`${keyPath}\` of the ${change.answer} answer, and the record before it admits that value already`
          );
        }
        held.add(value);
      }
      record.domains.set(keyPath, held);
    }
    for (const keyPath of sorted(Object.keys(removeValues))) {
      const held = record.domains.get(keyPath);
      for (const value of removeValues[keyPath] ?? []) {
        if (!before?.domains.get(keyPath)?.has(value)) {
          throw refused(
            `removes \`${value}\` at \`${keyPath}\` of the ${change.answer} answer, and the record before it admits no such value`
          );
        }
        held?.delete(value);
      }
      if (held?.size === 0) record.domains.delete(keyPath);
    }
    answers.set(change.answer, record);
  }
}

function applyRoutes(
  entry: NumberedEntry,
  routes: Map<string, Set<string>>,
  refused: (operation: string) => Error
): void {
  for (const route of repeated(entry.fixture.routes.map((change) => change.route))) {
    throw refused(`names ${route} twice`);
  }
  for (const change of entry.fixture.routes) {
    const before = routes.get(change.route);
    const addFieldPaths = change.addFieldPaths ?? [];
    const removeFieldPaths = change.removeFieldPaths ?? [];
    for (const fieldPath of repeated([...addFieldPaths, ...removeFieldPaths])) {
      throw refused(`names \`${fieldPath}\` of ${change.route} twice`);
    }
    if (change.change === "remove") {
      if (before === undefined) {
        throw refused(`removes ${change.route}, and the record before it holds no such route`);
      }
      if (addFieldPaths.length + removeFieldPaths.length > 0) {
        throw refused(`removes ${change.route} and changes it too`);
      }
      routes.delete(change.route);
      continue;
    }
    if (change.change === "add") {
      if (before !== undefined) {
        throw refused(`adds ${change.route}, and the record before it holds that route already`);
      }
      if (removeFieldPaths.length > 0) {
        throw refused(`adds ${change.route} and removes from it too`);
      }
    } else if (before === undefined) {
      throw refused(`changes ${change.route}, and the record before it holds no such route`);
    }
    const fieldPaths = new Set(before);
    for (const fieldPath of addFieldPaths) {
      if (before?.has(fieldPath)) {
        throw refused(
          `adds \`${fieldPath}\` to ${change.route}, and the record before it holds that field path already`
        );
      }
      fieldPaths.add(fieldPath);
    }
    for (const fieldPath of removeFieldPaths) {
      if (!before?.has(fieldPath)) {
        throw refused(
          `removes \`${fieldPath}\` from ${change.route}, and the record before it holds no such field path`
        );
      }
      fieldPaths.delete(fieldPath);
    }
    routes.set(change.route, fieldPaths);
  }
}

function withAnswerRows(
  entry: NumberedEntry,
  rows: readonly AnswerRow[],
  refused: (operation: string) => Error
): AnswerRow[] {
  const after = [...rows];
  for (const id of repeated(entry.fixture.answerRows.map((row) => row.id))) {
    throw refused(`adds two rows of the ${id} answer to answers.json`);
  }
  for (const added of entry.fixture.answerRows) {
    const typed = (added.typedSettings ?? [])
      .filter(({ until }) => !until)
      .map(({ key }) => ({ key, since: entry.number }));
    const ended = (added.typedSettings ?? []).filter(({ until }) => until).map(({ key }) => key);
    const at = after.findIndex((row) => row.id === added.id);
    const before = after[at];
    if (before === undefined) {
      if (ended.length > 0) {
        throw refused(
          `ends \`settings.${ended[0]}\` on the ${added.id} row of answers.json, and no row before it names that answer`
        );
      }
      after.push({
        id: added.id,
        routes: [...added.routes],
        since: entry.number,
        noBody: added.noBody,
        ...(typed.length > 0 ? { typedSettings: typed } : {}),
      });
      continue;
    }
    if (added.noBody !== before.noBody) {
      throw refused(
        `adds to the ${added.id} row of answers.json with noBody ${added.noBody}, and that row holds ${before.noBody}`
      );
    }
    for (const route of added.routes) {
      if (before.routes.includes(route)) {
        throw refused(
          `adds ${route} to the ${added.id} row of answers.json, and that row holds it already`
        );
      }
    }
    for (const { key } of typed) {
      if ((before.typedSettings ?? []).some((setting) => setting.key === key && !setting.until)) {
        throw refused(
          `types \`settings.${key}\` on the ${added.id} row of answers.json, and that row types it already`
        );
      }
    }
    const settings: { key: string; since: number; until?: number }[] = (
      before.typedSettings ?? []
    ).map((setting) => ({ ...setting }));
    for (const key of ended) {
      const held = settings.find((setting) => setting.key === key && !setting.until);
      if (held === undefined) {
        throw refused(
          `ends \`settings.${key}\` on the ${added.id} row of answers.json, and that row holds no typing of it with no end`
        );
      }
      held.until = entry.number - 1;
    }
    const typedSettings = [...settings, ...typed];
    after[at] = {
      ...before,
      routes: [...before.routes, ...added.routes],
      ...(typedSettings.length > 0 ? { typedSettings } : {}),
    };
  }
  return after;
}

function withEnumeratedRows(
  entry: NumberedEntry,
  rows: readonly EnumeratedFieldRow[],
  refused: (operation: string) => Error
): EnumeratedFieldRow[] {
  const after = [...rows];
  const fields = entry.fixture.enumeratedRows.map((row) => `${row.answer} ${row.keyPath}`);
  for (const field of repeated(fields)) {
    throw refused(`adds two rows of ${field} to enumerated-fields.json`);
  }
  for (const added of entry.fixture.enumeratedRows) {
    const at = after.findIndex(
      (row) => row.answer === added.answer && row.keyPath === added.keyPath
    );
    const before = after[at];
    let openFrom = before?.openFrom;
    if (added.open === true) {
      if (before === undefined) {
        throw refused(
          `opens \`${added.keyPath}\` of the ${added.answer} answer in enumerated-fields.json, and the rows before it hold no such row`
        );
      }
      if (openFrom !== undefined) {
        throw refused(
          `opens \`${added.keyPath}\` of the ${added.answer} answer in enumerated-fields.json, and that row is open from ${openFrom} already`
        );
      }
      openFrom = entry.number;
    }
    const held = new Set(before?.values.map(({ value }) => value));
    for (const value of added.values) {
      if (held.has(value)) {
        throw refused(
          `adds \`${value}\` to \`${added.keyPath}\` of the ${added.answer} answer in enumerated-fields.json, and that row holds it already`
        );
      }
      held.add(value);
    }
    const values = [
      ...(before?.values ?? []),
      ...added.values.map((value) => ({ value, since: entry.number })),
    ].sort((a, b) => byString(a.value, b.value));
    const row = {
      answer: added.answer,
      keyPath: added.keyPath,
      values,
      ...(openFrom !== undefined ? { openFrom } : {}),
    };
    if (before === undefined) after.push(row);
    else after[at] = row;
  }
  return after;
}

export interface EntryFixtureFile {
  readonly name: string;
  readonly id: string;
  readonly slug: string;
  readonly fixture: EntryFixture;
}

export function entryFixtures(dir: string, only: boolean): EntryFixtureFile[] {
  if (!existsSync(dir)) return [];
  const files: EntryFixtureFile[] = [];
  for (const name of sorted(readdirSync(dir))) {
    const match = ENTRY_FIXTURE_NAME.exec(name);
    if (match === null) {
      if (only) throw new Error(`${path.join(dir, name)} is no entry fixture <id>_<slug>.json`);
      continue;
    }
    const parsed = EntryFixture.safeParse(JSON.parse(readFileSync(path.join(dir, name), "utf8")));
    if (!parsed.success) {
      throw new Error(`${path.join(dir, name)} is no entry fixture: ${parsed.error.message}`);
    }
    files.push({
      name: name.slice(0, -".json".length),
      id: match[1] as string,
      slug: match[2] as string,
      fixture: parsed.data,
    });
  }
  return files;
}

export interface DaemonApiRecords {
  readonly last: number;
  readonly contract: number;
  readonly entries: readonly { readonly name: string; readonly number: number }[];
  readonly records: readonly ContractShape[];
  readonly requests: readonly RequestShape[];
  readonly answers: readonly AnswerRow[];
  readonly enumeratedFields: readonly EnumeratedFieldRow[];
}

export function daemonApiRecords(
  fixtureDir: string,
  read = (name: string): unknown => JSON.parse(readFileSync(path.join(fixtureDir, name), "utf8"))
): DaemonApiRecords {
  const released = z
    .array(z.number().int().positive())
    .min(1)
    .parse(read("released-contracts.json"));
  const last = Math.max(...released);
  const records = read("contract-shapes.json") as ContractShape[];
  const requests = read("request-shapes.json") as RequestShape[];
  const answers = read("answers.json") as AnswerRow[];
  const enumeratedFields = read("enumerated-fields.json") as EnumeratedFieldRow[];
  const base: ContractRecords = {
    contract: last,
    records: records.filter((record) => record.contract === last),
    requests: requests.filter((request) => request.contract === last),
    answers,
    enumeratedFields,
  };
  if (base.records.length === 0) {
    throw new Error(`contract-shapes.json holds no record of ${last}, L`);
  }
  const entries = entryFixtures(path.join(fixtureDir, "contracts"), true).map((file, rank) => ({
    name: file.name,
    number: last + rank + 1,
    fixture: file.fixture,
  }));
  const composed = composeEntries(base, entries);
  const newest = composed.at(-1) ?? base;
  const removed = new Set(
    entries.flatMap(({ fixture }) =>
      fixture.routes.filter((change) => change.change === "remove").map((change) => change.route)
    )
  );
  return {
    last,
    contract: newest.contract,
    entries: entries.map(({ name, number }) => ({ name, number })),
    records: [...records, ...composed.flatMap((contract) => contract.records)],
    requests: [...requests, ...composed.flatMap((contract) => contract.requests)],
    answers: newest.answers.map((row) =>
      row.routes.some((route) => removed.has(route))
        ? { ...row, routes: row.routes.filter((route) => !removed.has(route)) }
        : row
    ),
    enumeratedFields: newest.enumeratedFields,
  };
}
