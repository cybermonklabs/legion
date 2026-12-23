type Decoder = (value: unknown) => unknown;

function fields(source: string) {
  const result: string[] = [];
  let start = 0;
  let depth = 0;
  let quote = "";
  for (let at = 0; at < source.length; at++) {
    const char = source[at];
    if (quote) {
      if (char === "\\") at++;
      else if (char === quote) quote = "";
    } else if (char === "'" || char === "`" || char === '"') quote = char;
    else if (char === "(") depth++;
    else if (char === ")") depth--;
    else if (char === "," && depth === 0) {
      result.push(source.slice(start, at).trim());
      start = at + 1;
    }
  }
  result.push(source.slice(start).trim());
  return result;
}

function decoder(type: string): Decoder | undefined {
  const wrapped = /^(Nullable|LowCardinality|Array|Tuple)\((.*)\)$/.exec(type);
  if (wrapped) {
    const args = wrapped[2] ?? "";
    if (wrapped[1] === "Tuple") {
      const members = fields(args).map((field) => {
        const named = /^([A-Za-z_]\w*) (.+)$/.exec(field);
        return { name: named?.[1], decode: decoder(named?.[2] ?? field) };
      });
      if (!members.some(({ decode }) => decode)) return undefined;
      return (value) => {
        if (Array.isArray(value)) {
          for (const [i, member] of members.entries())
            if (member.decode) value[i] = member.decode(value[i]);
        } else if (value && typeof value === "object") {
          const record = value as Record<string, unknown>;
          for (const { name, decode } of members)
            if (name && decode && Object.hasOwn(record, name)) record[name] = decode(record[name]);
        }
        return value;
      };
    }
    const decode = decoder(args);
    if (!decode || wrapped[1] !== "Array") return decode;
    return (value) => {
      if (Array.isArray(value)) for (let i = 0; i < value.length; i++) value[i] = decode(value[i]);
      return value;
    };
  }
  if (!/^DateTime(?:64)?(?:\(.*\))?$/.test(type)) return undefined;
  const zone = /'([^']+)'/.exec(type)?.[1];
  return (value) => {
    if (value === null || typeof value !== "string" || value.includes("T")) return value;
    if (zone && zone !== "UTC" && zone !== "Etc/UTC")
      throw new Error("Normalize native timestamp columns to UTC in the SELECT.");
    if (!/^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d(?:\.\d+)?$/.test(value))
      throw new Error("The store returned an invalid timestamp.");
    return `${value.replace(" ", "T")}Z`;
  };
}

export function compactRows() {
  let names: string[] | undefined;
  let decoders: (Decoder | undefined)[] | undefined;
  return (line: string): Record<string, unknown> | undefined => {
    const values: unknown = JSON.parse(line);
    if (!Array.isArray(values)) throw new Error("Invalid typed store row.");
    if (!names) {
      if (!values.every((value) => typeof value === "string"))
        throw new Error("Invalid typed store column names.");
      names = values;
      return undefined;
    }
    if (values.length !== names.length) throw new Error("Invalid typed store column count.");
    if (!decoders) {
      if (!values.every((value) => typeof value === "string"))
        throw new Error("Invalid typed store column types.");
      decoders = values.map(decoder);
      return undefined;
    }
    const row: Record<string, unknown> = Object.create(null);
    for (let i = 0; i < names.length; i++) {
      const name = names[i];
      if (name !== undefined) row[name] = decoders[i]?.(values[i]) ?? values[i];
    }
    return row;
  };
}
