// The Go spelling helpers gen-go.ts and its renderers share. gen-go.ts writes its outputs when it
// is loaded, so a renderer cannot import it; the helpers live here, and gen-go.ts imports them too.

/** A snake_case or kebab-case word in Go's spelling, each part capitalised and `id` written `ID`:
 *  `stream_replaced` is `StreamReplaced`, `msg_id` is `MsgID`. */
export function goWord(word: string): string {
  return word
    .split(/[_-]/)
    .map((part) => (part === "id" ? "ID" : part.charAt(0).toUpperCase() + part.slice(1)))
    .join("");
}

/** One line of a Go const block for each of values: the constant prefix followed by the value in
 *  Go's spelling (goWord), set to the value itself. gofmt aligns the block. */
export function goNamedValues(prefix: string, values: readonly string[]): string {
  return values.map((value) => `\t${prefix}${goWord(value)} = ${JSON.stringify(value)}`).join("\n");
}

/** A Go expression compiling `pattern` with regexp.MustCompile, its source a Go raw string
 *  literal where it holds no backquote, so a backslash is written once, as the pattern has it. */
export function goRegexp(pattern: RegExp): string {
  if (pattern.flags !== "") {
    throw new Error(`${pattern} has flags, which a Go regexp writes another way`);
  }
  const source = pattern.source.includes("`")
    ? JSON.stringify(pattern.source)
    : `\`${pattern.source}\``;
  return `regexp.MustCompile(${source})`;
}

// splitAtSentinels is the text a builder puts around the values it interpolates: what comes
// before the first value, between each pair of them, and after the last, read by building it with
// one sentinel per value. A builder that stopped interpolating one of them, interpolated one
// twice, or interpolated them in another order throws here rather than generating Go that reads
// nothing like it.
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

/** The Go expression that concatenates `parts` around `values`, as splitAtSentinels read them:
 *  each part as a string literal, an empty one left out. */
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
