export function goWord(word: string): string {
  return word
    .split(/[_-]/)
    .map((part) => (part === "id" ? "ID" : part.charAt(0).toUpperCase() + part.slice(1)))
    .join("");
}

export function goNamedValues(prefix: string, values: readonly string[], type?: string): string {
  const typed = type === undefined ? "" : ` ${type}`;
  return values
    .map((value) => `\t${prefix}${goWord(value)}${typed} = ${JSON.stringify(value)}`)
    .join("\n");
}

export function goWordList(
  prefix: string,
  list: string,
  noun: string,
  source: string,
  values: readonly string[],
  type?: string
): string {
  return `const (
${goNamedValues(prefix, values, type)}
)

// ${list} is every ${noun}, in ${source}'s order.
var ${list} = []${type ?? "string"}{${values.map((value) => `${prefix}${goWord(value)}`).join(", ")}}`;
}

export function goRegexp(pattern: RegExp): string {
  if (pattern.flags !== "") {
    throw new Error(`${pattern} has flags, which a Go regexp writes another way`);
  }
  const source = pattern.source.includes("`")
    ? JSON.stringify(pattern.source)
    : `\`${pattern.source}\``;
  return `regexp.MustCompile(${source})`;
}

export function splitAtSentinels(built: string, ...sentinels: string[]): string[] {
  const parts: string[] = [];
  let rest = built;
  for (const sentinel of sentinels) {
    const at = rest.indexOf(sentinel);
    if (built.split(sentinel).length !== 2 || at < 0) {
      throw new Error(`cannot split ${JSON.stringify(built)} at the sentinel ${sentinel}`);
    }
    parts.push(rest.slice(0, at));
    rest = rest.slice(at + sentinel.length);
  }
  parts.push(rest);
  return parts;
}

export function goConcat(parts: readonly string[], values: readonly string[]): string {
  const terms = parts.flatMap((part, index) => {
    const value = values[index];
    return [
      ...(part === "" ? [] : [JSON.stringify(part)]),
      ...(value === undefined ? [] : [value]),
    ];
  });
  return terms.join(" + ");
}
