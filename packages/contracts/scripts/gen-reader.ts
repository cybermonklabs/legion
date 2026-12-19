import { readFileSync } from "node:fs";
import { relative, resolve } from "node:path";
import { parseArgs } from "node:util";
import type { OpenAPI3 } from "openapi-typescript";
import { answerGuard, compileChecks, componentRef, readerAjv, requestGuard } from "./contracts-ajv";
import { type Entry, fileId, parseRegisterFile } from "./contracts-register";
import { renderOpenAPITypes, writeRendered } from "./gen-api";

// Writes the reader module of one register entry into packages/contracts/generated/<id>/
// (docs/contracts.md, "Readers check what they read"), from the OpenAPI document its emitter
// wrote. The register step of each entry that lists `checks` or a `values` output runs it, with
// the entry's own register file:
//
//   bun packages/contracts/scripts/gen-reader.ts --entry <register file> --document <path> --out-root <dir>
//   bun packages/contracts/scripts/gen-reader.ts --entry <register file> --list-outputs
//
// It writes `types.ts`, the document's types as gen-api.ts renders them; for an entry that lists
// checks, `check.js`, the standalone Ajv module of those checks alone (contracts-ajv.ts), and
// `check.d.ts`, the type of each guard; and `index.ts`, which exports the types, `is<Name>` for
// each answer check, `isRequest<Name>` for each request check, and `values`, the data of the
// entry's values output, typed by the schema it names. It writes the module of the entry its step
// names, so its list prints that entry's outputs.

const GENERATED = "packages/contracts/generated";

/** The guards and the values an entry's reader module exports. */
interface Reader {
  id: string;
  answers: string[];
  requests: string[];
  values?: { path: string; schema: string };
}

function readerOf(entry: Entry): Reader {
  const values = entry.steps.flatMap((step) =>
    step.outputs.flatMap((output) =>
      output.kind === "values" && output.schema !== undefined
        ? [{ path: output.path, schema: output.schema }]
        : []
    )
  );
  if (values.length > 1) {
    throw new Error(
      `${entry.file}: its reader module exports one values, and it names ${values.length} values outputs: ${values.map(({ path }) => path).join(", ")}`
    );
  }
  return {
    id: entry.id ?? fileId(entry),
    answers: entry.checks?.answers ?? [],
    requests: entry.checks?.requests ?? [],
    values: values[0],
  };
}

/** The files the reader module of `reader` is, under packages/contracts/generated/<id>/. */
function outputsOf(reader: Reader) {
  const checked = reader.answers.length + reader.requests.length > 0;
  return {
    types: `${GENERATED}/${reader.id}/types.ts`,
    check: checked ? `${GENERATED}/${reader.id}/check.js` : undefined,
    declarations: checked ? `${GENERATED}/${reader.id}/check.d.ts` : undefined,
    index: `${GENERATED}/${reader.id}/index.ts`,
  };
}

/** `check.d.ts`: each guard check.js exports, typed by the schema it checks. */
function renderDeclarations(header: string, reader: Reader): string {
  const names = [...new Set([...reader.answers, ...reader.requests])].sort();
  const answers = reader.answers.map(
    (name) =>
      `/** Whether \`value\` reads as a ${name} answer: it may hold a member ${name} does not name,\n * and a required member missing or of another type refuses it. */\nexport declare function ${answerGuard(name)}(value: unknown): value is ${name};`
  );
  const requests = reader.requests.map(
    (name) =>
      `/** Whether \`value\` is a ${name} request as the document states it. */\nexport declare function ${requestGuard(name)}(value: unknown): value is ${name};`
  );
  return `${header}\n\nimport type { ${names.join(", ")} } from "./types";\n\n${[...answers, ...requests].join("\n\n")}\n`;
}

/** `index.ts`: the types, the guards and the values. */
function renderIndex(header: string, reader: Reader, values: unknown): string {
  const guards = [...reader.answers.map(answerGuard), ...reader.requests.map(requestGuard)].sort();
  const lines = [header, ""];
  if (reader.values !== undefined)
    lines.push(`import type { ${reader.values.schema} } from "./types";`, "");
  lines.push('export type * from "./types";');
  if (guards.length > 0) lines.push(`export { ${guards.join(", ")} } from "./check.js";`);
  if (reader.values !== undefined) {
    lines.push(
      "",
      `/** The data of ${reader.values.path}, a ${reader.values.schema}. */`,
      `export const values: ${reader.values.schema} = ${JSON.stringify(values, null, 2)};`
    );
  }
  return `${lines.join("\n")}\n`;
}

/** The data of the values output, checked against its schema as the document states it: the
 * writer's own data is held to the writer's own schema. */
function readValues(reader: Reader, outRoot: string, document: OpenAPI3): unknown {
  if (reader.values === undefined) return undefined;
  const { path, schema } = reader.values;
  if (document.components?.schemas?.[schema] === undefined) {
    throw new Error(
      `${reader.id}: its values output ${path} names ${schema}, which its document holds no component schema of`
    );
  }
  const values: unknown = JSON.parse(readFileSync(resolve(outRoot, path), "utf8"));
  const { ajv, resources } = readerAjv(reader.id, document);
  const check = ajv.getSchema(componentRef(resources.document, schema));
  if (check === undefined || !check(values)) {
    throw new Error(
      `${reader.id}: its values output ${path} is no ${schema}: ${ajv.errorsText(check?.errors, { dataVar: path })}`
    );
  }
  return values;
}

async function main(argv: string[]) {
  // A flag that is missing its value, or an unknown one, throws here before anything is written.
  const { values: flags } = parseArgs({
    args: argv,
    options: {
      entry: { type: "string" },
      document: { type: "string" },
      "out-root": { type: "string" },
      "list-outputs": { type: "boolean" },
    },
    strict: true,
    allowPositionals: false,
  });
  if (flags.entry === undefined) {
    throw new Error(
      "gen-reader writes the reader module of one entry: name its register file with --entry"
    );
  }
  const reader = readerOf(parseRegisterFile(flags.entry, readFileSync(flags.entry, "utf8")));
  const outputs = outputsOf(reader);
  if (flags["list-outputs"]) {
    console.log(
      Object.values(outputs)
        .filter((path) => path !== undefined)
        .join("\n")
    );
    return;
  }
  if (flags.document === undefined || flags["out-root"] === undefined) {
    throw new Error(
      "gen-reader reads the entry's document from --document and writes under --out-root: name both"
    );
  }
  const outRoot = resolve(flags["out-root"]);
  const documentPath = resolve(flags.document);
  const document = JSON.parse(readFileSync(documentPath, "utf8")) as OpenAPI3;
  if (typeof document.openapi !== "string") {
    throw new Error(
      `${reader.id}: ${flags.document} is no OpenAPI document, which a reader module is rendered from`
    );
  }
  const header = `// Code generated by scripts/gen-reader.ts from ${relative(outRoot, documentPath)} and ${flags.entry} by \`bun run contracts\`. DO NOT EDIT: it is not committed.`;
  const rendered: Record<string, string> = {
    [outputs.types]: await renderOpenAPITypes(document, header, false),
    [outputs.index]: renderIndex(header, reader, readValues(reader, outRoot, document)),
  };
  if (outputs.check !== undefined && outputs.declarations !== undefined) {
    rendered[outputs.check] = `${header}\n${compileChecks(reader.id, document, reader)}\n`;
    rendered[outputs.declarations] = renderDeclarations(header, reader);
  }
  await writeRendered(outRoot, rendered);
}

if (import.meta.main) await main(process.argv.slice(2));
