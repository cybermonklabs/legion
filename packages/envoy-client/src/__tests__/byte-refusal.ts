export interface ByteRefusal {
  readonly code: string | undefined;
  readonly field: string | undefined;
  readonly bytes: readonly number[];
  readonly characters: readonly number[];
  readonly lines: number;
}

export function byteRefusal(text: string, field: string): ByteRefusal {
  const code = /^([A-Z][A-Z0-9_]*): /.exec(text)?.[1];
  const words = code === undefined ? text : text.slice(code.length + 2);
  return {
    code,
    field: new RegExp(`(?<![\\w-])${field}(?![\\w-])`).test(words) ? field : undefined,
    bytes: [...words.matchAll(/(?<![\w+-])(?:U\+([0-9A-F]{4,6})|0x([0-9A-F]{2}))(?![\w-])/gi)].map(
      ([, point, byte]) => Number.parseInt(point ?? byte ?? "", 16)
    ),
    characters: [...words.matchAll(/(?<![\w+-])\d+(?![\w+-])/g)].map(([digits]) => Number(digits)),
    lines: text.split("\n").length - 1,
  };
}

export function refusedBytes(
  code: "NUL_CHARACTER" | "INVALID_UTF8",
  field: string,
  byte: number,
  character: number,
  lines = 1
): ByteRefusal {
  return { code, field, bytes: [byte], characters: [character], lines };
}
