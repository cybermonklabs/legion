type HandoffRowValue =
  | { readonly shape: "prose" | "value"; readonly text: string }
  | { readonly shape: "json"; readonly value: object };

export type HandoffRow = {
  readonly field: string;
  readonly entry: number | undefined;
  readonly label: string;
  readonly path: string;
} & HandoffRowValue;

function rowValue(value: unknown): HandoffRowValue {
  if (typeof value === "string") return { shape: "prose", text: value };
  if (value !== null && typeof value === "object") return { shape: "json", value };
  return { shape: "value", text: JSON.stringify(value) };
}

export function handoffRows(body: string): HandoffRow[] | undefined {
  let parsed: unknown;
  try {
    parsed = JSON.parse(body);
  } catch {
    return undefined;
  }
  if (parsed === null || typeof parsed !== "object" || Array.isArray(parsed)) return undefined;
  const rows: HandoffRow[] = [];
  for (const [field, value] of Object.entries(parsed)) {
    if (field === "proof" && Array.isArray(value)) {
      value.forEach((item: unknown, index) => {
        const entry = index + 1;
        rows.push({
          entry,
          field,
          label: `proof ${entry}`,
          path: `/proof/${index}`,
          ...rowValue(item),
        });
      });
    } else {
      const token = field.replaceAll("~", "~0").replaceAll("/", "~1");
      rows.push({ entry: undefined, field, label: field, path: `/${token}`, ...rowValue(value) });
    }
  }
  return rows;
}

interface OpenValue {
  readonly keys: readonly string[] | undefined;
  readonly members: readonly unknown[];
  written: number;
}

export function jsonText(value: unknown): string {
  let text = "";
  const open: OpenValue[] = [];
  let next: unknown = value;
  for (;;) {
    if (Array.isArray(next)) {
      text += "[";
      open.push({ keys: undefined, members: next, written: 0 });
    } else if (next !== null && typeof next === "object") {
      text += "{";
      open.push({ keys: Object.keys(next), members: Object.values(next), written: 0 });
    } else {
      text += JSON.stringify(next);
    }
    let inside = open.at(-1);
    while (inside !== undefined && inside.written === inside.members.length) {
      text += inside.keys === undefined ? "]" : "}";
      open.pop();
      inside = open.at(-1);
    }
    if (inside === undefined) return text;
    if (inside.written > 0) text += ",";
    if (inside.keys !== undefined) text += `${JSON.stringify(inside.keys[inside.written])}:`;
    next = inside.members[inside.written];
    inside.written += 1;
  }
}
