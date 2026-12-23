// Bun's JUnit writer drops only the C0 characters XML 1.0 cannot represent.
// Keep the raw title for registration and use this projection only for cap keys.
// biome-ignore lint/suspicious/noControlCharactersInRegex: Match the C0 bytes that Bun drops in JUnit.
const NON_XML_CONTROLS = /[\x00-\x08\x0b\x0c\x0e-\x1f]/g;

export function junitTitle(title: string): string {
  return title.replace(NON_XML_CONTROLS, "");
}

// Bun 1.4.4 formats table titles before registering them (`jest.rs`, format_label).
// Keep the byte cursor: a missing $property preserves its spelling but consumes the next byte.
function identifierStart(byte: number): boolean {
  return byte === 36 || byte === 95 || (byte | 32) >= 97 && (byte | 32) <= 122;
}

function identifierContinue(byte: number): boolean {
  return identifierStart(byte) || byte >= 48 && byte <= 57;
}

function propertyAt(value: object, path: string): unknown {
  let item: unknown = value;
  for (const segment of path.split(".")) {
    if (item == null) throw new TypeError(`Cannot read ${segment} from ${item}`);
    const object = Object(item) as Record<string, unknown>;
    if (!(segment in object)) return undefined;
    item = object[segment];
  }
  return item;
}

export function tableTitle(template: string, row: unknown, index: number): string {
  const args = Array.isArray(row) ? row : [row];
  const first: unknown = args[0];
  const propertySource = first !== null && (typeof first === "object" || typeof first === "function") ? first : null;
  if (args.length === 0 || (!template.includes("%") && (!propertySource || !template.includes("$")))) return template;

  const text = Buffer.from(template);
  let title = "";
  let from = 0;
  let at = 0;
  for (let i = 0; i + 1 < text.length; i++) {
    if (text[i] === 36 && propertySource) {
      const begin = i + 1;
      let end = begin;
      title += text.toString("utf8", from, i);
      if (identifierStart(text[end])) {
        end++;
        while (identifierContinue(text[end]) || text[end] === 46 && identifierContinue(text[end + 1])) end++;
        const value = propertyAt(propertySource, text.toString("utf8", begin, end));
        if (value != null) {
          title += typeof value === "string" ? value : Bun.inspect(value);
          from = end;
          i = end - 1;
          continue;
        }
      } else {
        while (text[end] !== 36 && identifierContinue(text[end])) end++;
      }
      title += text.toString("utf8", i, end);
      i = end;
      from = end + 1;
    } else if (text[i] === 37 && at < args.length) {
      const value: unknown = args[at];
      const format = String.fromCharCode(text[i + 1]);
      const original = `%${format}`;
      title += text.toString("utf8", from, i);
      switch (format) {
        case "#": title += String(index); break;
        case "%": title += "%"; break;
        case "s": title += typeof value === "string" ? value : original; at++; break;
        case "i": title += Number.isSafeInteger(value) && !Object.is(value, -0) ? String(value) : original; at++; break;
        case "d":
        case "f": title += typeof value === "number" ? String(value) : original; at++; break;
        case "j":
        case "o": title += JSON.stringify(value) ?? ""; at++; break;
        case "p": title += Bun.inspect(value); at++; break;
        default:
          from = i + 1;
          continue;
      }
      from = ++i + 1;
    }
  }
  return title + text.toString("utf8", from);
}
