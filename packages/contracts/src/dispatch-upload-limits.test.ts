import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { UPLOAD_MAX_BYTES, UPLOAD_REQUEST_MAX_BYTES } from "./dispatch-api-constants";

function goInitializer(path: string, name: string): string {
  const location = join(import.meta.dir, "../../envoy/internal/dispatch", path);
  let source: string;
  try {
    source = readFileSync(location, "utf8");
  } catch (cause) {
    throw new Error(`cannot read the Go declaration ${name} in ${location}`, { cause });
  }
  const declaration = new RegExp(
    `^[\\t ]*(?:(?:const|var) )?${name}[\\t ]*=[\\t ]*([^\\r\\n/]+)`,
    "gm"
  );
  const matches = [...source.matchAll(declaration)];
  const body = matches[0]?.[1]?.trim();
  if (matches.length !== 1 || !body) {
    throw new Error(`${path} must declare ${name} exactly once, found ${matches.length}`);
  }
  return body;
}

function goBytes(expression: string, constants: Readonly<Record<string, bigint>> = {}): bigint {
  function operand(token: string): bigint {
    const word = token.trim();
    if (Object.hasOwn(constants, word)) return constants[word] as bigint;
    if (/^[0-9]+(?:_[0-9]+)*$/.test(word)) return BigInt(word.replaceAll("_", ""));
    throw new Error(`cannot evaluate Go operand ${JSON.stringify(word)} in ${expression}`);
  }

  const shifts = (term: string) =>
    term
      .split("<<")
      .map(operand)
      .reduce((left, right) => left << right);
  const [first = "", ...rest] = expression.split(/([+-])/);
  let value = shifts(first);
  for (let index = 0; index < rest.length; index += 2) {
    const next = shifts(rest[index + 1] ?? "");
    value = rest[index] === "+" ? value + next : value - next;
  }
  return value;
}

test("Go upload expressions evaluate shifts before addition", () => {
  expect(goBytes("object + 1<<20", { object: 25n })).toBe(1_048_601n);
});

test("the TypeScript object and upload request limits equal the Go server limits", () => {
  const object = goBytes(goInitializer("files/store.go", "MaxObjectSize"));
  const artifact = goBytes(goInitializer("api/core/wirekit/artifacts.go", "MaxArtifactBlobSize"), {
    "files.MaxObjectSize": object,
  });
  const limits = { MaxArtifactBlobSize: artifact };
  const keyedBody = goBytes(
    goInitializer("api/core/wirekit/request_keys.go", "KeyedBodyMax"),
    limits
  );
  const initializer = goInitializer("api/core/wirekit/routes_versions.go", "UploadBodyLimit");
  const bytes = /^BodyLimitOf\(([^,]+),\s*\w+\)$/.exec(initializer)?.[1];
  if (bytes === undefined) throw new Error(`cannot read UploadBodyLimit.Bytes from ${initializer}`);
  const upload = goBytes(bytes, { ...limits, KeyedBodyMax: keyedBody });
  expect({ object, artifact, exported: BigInt(UPLOAD_MAX_BYTES) }).toEqual({
    object: 26_214_400n,
    artifact: 26_214_400n,
    exported: 26_214_400n,
  });
  expect({ keyedBody, upload, exported: BigInt(UPLOAD_REQUEST_MAX_BYTES) }).toEqual({
    keyedBody: 27_262_976n,
    upload: 27_262_976n,
    exported: 27_262_976n,
  });
});
