import * as copy from "../src/envoy-native-copy";
import * as fanout from "../src/envoy-native-fanout";
import { type FormField, type Forms, numberRange } from "../src/envoy-native-forms";

interface NumberCase {
  readonly form: string;
  readonly header?: string;
  readonly path: readonly string[];
  readonly go: readonly string[];
  readonly kind: string;
  readonly zero: boolean;
  readonly read_optional?: true;
  readonly most: string;
  readonly past: string;
}

function numberCase(
  form: string,
  field: FormField,
  path: readonly string[],
  go: readonly string[],
  readOptional: boolean
): NumberCase[] {
  const range = numberRange(field);
  if (range === undefined) return [];
  const item = field.kind === "uints" ? ["0"] : [];
  return [
    {
      form,
      ...("header" in field && typeof field.header === "string" ? { header: field.header } : {}),
      path: [...path, field.name, ...item],
      go: [...go, field.go, ...item],
      kind: field.kind,
      zero: range.least === 0n,
      ...(readOptional ? { read_optional: true } : {}),
      most: String(range.most),
      past: String(range.most + 1n),
    },
  ];
}

function casesOf(
  forms: Forms,
  root: string,
  name: string,
  path: readonly string[],
  go: readonly string[],
  readOptional = false
): NumberCase[] {
  const fields = forms[name];
  if (fields === undefined) throw new Error(`${name} is no form of its table`);
  return fields.flatMap((field) => {
    if (!(field.kind in forms)) return numberCase(root, field, path, go, readOptional);
    const index = field.exactly === undefined && field.many === undefined ? [] : ["0"];
    return casesOf(
      forms,
      root,
      field.kind,
      [...path, field.name, ...index],
      [...go, field.go, ...index],
      readOptional || field.readOptional !== undefined
    );
  });
}

function rootCases(forms: Forms): NumberCase[] {
  const nested = new Set(Object.values(forms).flatMap((fields) => fields.map((f) => f.kind)));
  return Object.keys(forms)
    .filter((name) => !nested.has(name))
    .flatMap((root) => casesOf(forms, root, root, [], []));
}

function renderCase(c: NumberCase): string {
  const members = Object.entries(c).map(
    ([key, value]) =>
      `      ${JSON.stringify(key)}: ${
        Array.isArray(value)
          ? `[${value.map((item) => JSON.stringify(item)).join(", ")}]`
          : JSON.stringify(value)
      }`
  );
  return `    {\n${members.join(",\n")}\n    }`;
}

export function renderEnvoyNativeNumbers(): string {
  const cases = [
    ...rootCases({ CopyHeader: copy.COPY_HEADER_FIELDS }),
    ...rootCases(copy.COPY_WIRE_FORMS),
    ...rootCases(fanout.FANOUT_WIRE_FORMS),
  ];
  return `{\n  "numbers": [\n${cases.map(renderCase).join(",\n")}\n  ]\n}\n`;
}
