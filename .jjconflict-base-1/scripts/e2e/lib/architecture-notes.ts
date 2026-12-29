export const noKind = "-";

export function edgesOf(file: string, text: string): Map<string, string> {
  if (!/^\uFEFF?---\r?(?:\n|$)/.test(text)) throw new Error(`${file} opens with no front matter`);
  const front = /^\uFEFF?---\r?\n((?:[^\n]*\n)*?)---\r?(?:\n|$)/.exec(text);
  if (front === null) throw new Error(`${file} has unclosed front matter (no closing --- line)`);
  let fields: unknown;
  try {
    fields = Bun.YAML.parse(front[1] ?? "");
  } catch (error) {
    throw new Error(`the front matter of ${file}: ${error}`);
  }
  const written =
    typeof fields === "object" && fields !== null && !Array.isArray(fields)
      ? (fields as Record<string, unknown>).depends_on
      : undefined;
  const edges = new Map<string, string>();
  if (written === undefined || written === null) return edges;
  if (Array.isArray(written)) {
    for (const target of written) edges.set(String(target), noKind);
    return edges;
  }
  if (typeof written === "object") {
    for (const [target, kind] of Object.entries(written)) {
      edges.set(target, kind === null || kind === "" ? noKind : String(kind));
    }
    return edges;
  }
  throw new Error(
    `${file} writes depends_on as ${JSON.stringify(written)}, neither a mapping of each target to its kind nor a list`
  );
}
