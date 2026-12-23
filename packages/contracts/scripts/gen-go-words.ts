export function goWord(word: string): string {
  return word
    .split(/[_-]/)
    .map((part) => (part === "id" ? "ID" : part.charAt(0).toUpperCase() + part.slice(1)))
    .join("");
}

export function goNamedValues(prefix: string, values: readonly string[]): string {
  return values.map((value) => `\t${prefix}${goWord(value)} = ${JSON.stringify(value)}`).join("\n");
}

export function goTypedWords(
  type: string,
  prefix: string,
  list: string,
  values: readonly string[],
  listComment?: string
): string {
  const constants = values
    .map((value) => `\t${prefix}${goWord(value)} ${type} = ${JSON.stringify(value)}`)
    .join("\n");
  const names = values.map((value) => `${prefix}${goWord(value)}`).join(", ");
  const comment = listComment === undefined ? "" : `// ${listComment}\n`;
  return `const (\n${constants}\n)\n\n${comment}var ${list} = []${type}{${names}}`;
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
