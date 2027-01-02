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

export function goConstBlock(
  comment: string,
  entries: readonly (readonly [string, string | number])[]
): string {
  const lines = entries.map(
    ([name, value]) => `\t${name} = ${typeof value === "string" ? JSON.stringify(value) : value}`
  );
  return `${comment}\nconst (\n${lines.join("\n")}\n)\n`;
}

export function checkListed(source: string, module: object, listed: readonly string[]): void {
  for (const name of Object.keys(module)) {
    if (/^[A-Z][A-Z0-9_]*$/.test(name) && !listed.includes(name)) {
      throw new Error(`${source}'s ${name} has no Go name`);
    }
  }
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

function flaglessSource(pattern: RegExp): string {
  if (pattern.flags !== "") {
    throw new Error(`${pattern} has flags, which a Go regexp writes another way`);
  }
  return pattern.source;
}

function goRawString(text: string): string {
  return text.includes("`") ? JSON.stringify(text) : `\`${text}\``;
}

/** The Go string of `text`, whose characters are of the basic plane, in printable ASCII alone. */
export function goASCIIString(text: string): string {
  return JSON.stringify(text).replace(
    /[^ -~]/g,
    (character) => `\\u${character.charCodeAt(0).toString(16).padStart(4, "0")}`
  );
}

export function goRegexp(pattern: RegExp): string {
  return `sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(${goRawString(flaglessSource(pattern))}) })`;
}

/** The Go string of a pattern anchored at both ends, with its two anchors removed. */
export function goRegexpShape(pattern: RegExp): string {
  const source = flaglessSource(pattern);
  if (!source.startsWith("^") || !source.endsWith("$") || source.endsWith("\\$")) {
    throw new Error(`${pattern} is not anchored at both ends, so it has no unanchored shape`);
  }
  return goRawString(source.slice(1, -1));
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

export function blockComment(text: string, prefix: string) {
  const lines: string[] = [];
  let line = "";
  for (const word of text.split(/\s+/)) {
    const candidate = line === "" ? word : `${line} ${word}`;
    if (line !== "" && prefix.length + candidate.length > 100) {
      lines.push(prefix + line);
      line = word;
    } else {
      line = candidate;
    }
  }
  if (line !== "") lines.push(prefix + line);
  return lines;
}
