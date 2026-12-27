import {
  type CssDeclaration,
  declarationsWithTrailingComment,
  quotedEnd,
  ruleDeclarations,
} from "./css-source";

export type ColorNotation =
  | "hex3"
  | "hex4"
  | "hex6"
  | "hex8"
  | "escaped-hex"
  | "rgb"
  | "rgba"
  | "hsl"
  | "hsla"
  | "oklch"
  | "oklab"
  | "named";

export interface ColorUse {
  readonly literal: string;
  readonly notation: ColorNotation;
  readonly property: string;
  readonly line: number;
  readonly annotation: string | null;
}

const COLOR_PROPERTY_PATTERN =
  /^(?:color|background(?:-color)?|border(?:-(?:top|right|bottom|left|block|inline|block-start|block-end|inline-start|inline-end))?(?:-color)?|outline(?:-color)?|text-decoration(?:-color)?|column-rule(?:-color)?|caret-color|accent-color|fill|stroke|box-shadow|text-shadow)$/;

const MASK_PROPERTY_PATTERN = /^mask(?:-image)?$/;

const NOTATION_BY_FUNCTION: Record<string, ColorNotation | undefined> = {
  rgb: "rgb",
  rgba: "rgba",
  hsl: "hsl",
  hsla: "hsla",
  oklch: "oklch",
  oklab: "oklab",
};

const NOTATION_BY_HEX_DIGITS: Record<number, ColorNotation | undefined> = {
  3: "hex3",
  4: "hex4",
  6: "hex6",
  8: "hex8",
};

const NAMED_COLORS: ReadonlySet<string> = new Set([
  "aliceblue",
  "antiquewhite",
  "aqua",
  "aquamarine",
  "azure",
  "beige",
  "bisque",
  "black",
  "blanchedalmond",
  "blue",
  "blueviolet",
  "brown",
  "burlywood",
  "cadetblue",
  "chartreuse",
  "chocolate",
  "coral",
  "cornflowerblue",
  "cornsilk",
  "crimson",
  "cyan",
  "darkblue",
  "darkcyan",
  "darkgoldenrod",
  "darkgray",
  "darkgreen",
  "darkgrey",
  "darkkhaki",
  "darkmagenta",
  "darkolivegreen",
  "darkorange",
  "darkorchid",
  "darkred",
  "darksalmon",
  "darkseagreen",
  "darkslateblue",
  "darkslategray",
  "darkslategrey",
  "darkturquoise",
  "darkviolet",
  "deeppink",
  "deepskyblue",
  "dimgray",
  "dimgrey",
  "dodgerblue",
  "firebrick",
  "floralwhite",
  "forestgreen",
  "fuchsia",
  "gainsboro",
  "ghostwhite",
  "gold",
  "goldenrod",
  "gray",
  "green",
  "greenyellow",
  "grey",
  "honeydew",
  "hotpink",
  "indianred",
  "indigo",
  "ivory",
  "khaki",
  "lavender",
  "lavenderblush",
  "lawngreen",
  "lemonchiffon",
  "lightblue",
  "lightcoral",
  "lightcyan",
  "lightgoldenrodyellow",
  "lightgray",
  "lightgreen",
  "lightgrey",
  "lightpink",
  "lightsalmon",
  "lightseagreen",
  "lightskyblue",
  "lightslategray",
  "lightslategrey",
  "lightsteelblue",
  "lightyellow",
  "lime",
  "limegreen",
  "linen",
  "magenta",
  "maroon",
  "mediumaquamarine",
  "mediumblue",
  "mediumorchid",
  "mediumpurple",
  "mediumseagreen",
  "mediumslateblue",
  "mediumspringgreen",
  "mediumturquoise",
  "mediumvioletred",
  "midnightblue",
  "mintcream",
  "mistyrose",
  "moccasin",
  "navajowhite",
  "navy",
  "oldlace",
  "olive",
  "olivedrab",
  "orange",
  "orangered",
  "orchid",
  "palegoldenrod",
  "palegreen",
  "paleturquoise",
  "palevioletred",
  "papayawhip",
  "peachpuff",
  "peru",
  "pink",
  "plum",
  "powderblue",
  "purple",
  "rebeccapurple",
  "red",
  "rosybrown",
  "royalblue",
  "saddlebrown",
  "salmon",
  "sandybrown",
  "seagreen",
  "seashell",
  "sienna",
  "silver",
  "skyblue",
  "slateblue",
  "slategray",
  "slategrey",
  "snow",
  "springgreen",
  "steelblue",
  "tan",
  "teal",
  "thistle",
  "tomato",
  "turquoise",
  "violet",
  "wheat",
  "white",
  "whitesmoke",
  "yellow",
  "yellowgreen",
]);

const ANNOTATION_PATTERN = /^([a-z]+(?:-[a-z0-9]+)+)(?:\s+at\s+[\d.]+%\s+alpha)?$/;

const HEX_DIGIT_PATTERN = /[0-9a-fA-F]/;
const VALUE_TOKEN_PATTERN =
  /(?:[\w\-\u0080-\uFFFF]|\\(?:[0-9a-fA-F]{1,6}(?:\r\n|[\t\n\f\r ])?|[^\n\f\r]))+/y;
const IDENT_ESCAPE_PATTERN = /\\(?:([0-9a-fA-F]{1,6})(?:\r\n|[\t\n\f\r ])?|([^\n\f\r]))/g;
const HASH_SUFFIX_PATTERN = /[\w\\\-\u0080-\uFFFF]/;

function identifierName(token: string): string {
  return token
    .replace(IDENT_ESCAPE_PATTERN, (_escape, hex: string | undefined, char: string | undefined) => {
      if (hex === undefined) return char ?? "";
      const scalar = Number.parseInt(hex, 16);
      return scalar === 0 || scalar > 0x10ffff ? "\uFFFD" : String.fromCodePoint(scalar);
    })
    .toLowerCase();
}

interface FoundColor {
  readonly literal: string;
  readonly notation: ColorNotation;
  readonly end: number;
}

interface ValueContents {
  readonly colors: readonly FoundColor[];
  readonly urls: readonly string[];
}

function colorsForProperty(property: string, colors: readonly FoundColor[]): readonly FoundColor[] {
  return COLOR_PROPERTY_PATTERN.test(property) || property.startsWith("--")
    ? colors
    : colors.filter(({ notation }) => notation === "hex6" || notation === "rgb");
}

export function findColors(css: string): readonly ColorUse[] {
  const uses: ColorUse[] = [];
  for (const { property, value, line, comment } of declarationsWithTrailingComment(css)) {
    const { colors, urls } = readValue(value);
    const swatch = comment === undefined ? null : (ANNOTATION_PATTERN.exec(comment)?.[1] ?? null);
    for (const { literal, notation, end } of colorsForProperty(property, colors)) {
      uses.push({
        literal,
        notation,
        property,
        line,
        annotation: end === value.length ? swatch : null,
      });
    }
    if (MASK_PROPERTY_PATTERN.test(property)) continue;
    for (const url of urls) {
      for (const { literal, notation } of readSvgColors(url)) {
        uses.push({ literal, notation, property, line, annotation: null });
      }
    }
  }
  return uses;
}

function readValue(text: string): ValueContents {
  const colors: FoundColor[] = [];
  const urls: string[] = [];
  let index = 0;

  while (index < text.length) {
    const char = text[index];
    if (char === '"' || char === "'") {
      index = quotedEnd(text, index);
      continue;
    }

    if (char === "#" || (char === "%" && text.startsWith("%23", index))) {
      const prefix = char === "#" ? 1 : 3;
      let end = index + prefix;
      while (end < text.length && HEX_DIGIT_PATTERN.test(text.charAt(end))) {
        end += 1;
      }
      const hex = NOTATION_BY_HEX_DIGITS[end - index - prefix];
      if (
        hex !== undefined &&
        (end === text.length || !HASH_SUFFIX_PATTERN.test(text.charAt(end)))
      ) {
        colors.push({
          literal: text.slice(index, end),
          notation: char === "#" ? hex : "escaped-hex",
          end,
        });
      }
      index = end;
      continue;
    }

    VALUE_TOKEN_PATTERN.lastIndex = index;
    const token = VALUE_TOKEN_PATTERN.exec(text)?.[0];
    if (token !== undefined) {
      const end = index + token.length;
      const name = identifierName(token);

      if (text[end] === "(") {
        const notation = Object.hasOwn(NOTATION_BY_FUNCTION, name)
          ? NOTATION_BY_FUNCTION[name]
          : undefined;
        if (notation !== undefined) {
          const close = readBalanced(text, end);
          colors.push({ literal: text.slice(index, close), notation, end: close });
          index = close;
        } else if (name === "url") {
          const close = readBalanced(text, end);
          urls.push(text.slice(end + 1, Math.max(end + 1, close - 1)));
          index = close;
        } else {
          index = end + 1;
        }
        continue;
      }

      if (NAMED_COLORS.has(name)) {
        colors.push({ literal: text.slice(index, end), notation: "named", end });
      }
      index = end;
      continue;
    }

    index += 1;
  }

  return { colors, urls };
}

const SVG_PAINT_PROPERTY = /^(?:color|fill|stroke|stop-color|flood-color|lighting-color)$/;

function readSvgColors(url: string): FoundColor[] {
  const data = /^data:image\/svg\+xml((?:;[^,]*)?),(.*)$/is.exec(
    url.trim().replace(/^["']|["']$/g, "")
  );
  if (data === null) return [];
  const [, metadata, body] = data;
  if (metadata === undefined || body === undefined) return [];
  let svg: string;
  try {
    const payload = decodeURIComponent(
      body.replace(/%(?![0-9a-fA-F]{2})/g, "%25").replace(/%23/g, "%2523")
    );
    svg = metadata.toLowerCase().endsWith(";base64")
      ? new TextDecoder().decode(Uint8Array.fromBase64(payload))
      : payload;
  } catch {
    return [];
  }
  const document = new DOMParser().parseFromString(svg, "image/svg+xml");
  const colors: FoundColor[] = [];
  const addDeclarations = (declarations: readonly CssDeclaration[]): void => {
    for (const { property, value } of declarations) {
      const found = readValue(value).colors;
      colors.push(
        ...(SVG_PAINT_PROPERTY.test(property) ? found : colorsForProperty(property, found))
      );
    }
  };
  for (const element of document.querySelectorAll("*")) {
    for (const { name, value } of element.attributes) {
      if (SVG_PAINT_PROPERTY.test(name)) colors.push(...readValue(value).colors);
      if (name === "style") addDeclarations(ruleDeclarations(value));
    }
    if (element.localName === "style") {
      addDeclarations(declarationsWithTrailingComment(element.textContent ?? ""));
    }
  }
  return colors;
}

function readBalanced(text: string, open: number): number {
  let depth = 0;
  let index = open;
  while (index < text.length) {
    const char = text[index];
    if (char === "\\") {
      index += 2;
      continue;
    }
    if (char === '"' || char === "'") {
      index = quotedEnd(text, index);
      continue;
    }
    if (char === "(") {
      depth += 1;
    } else if (char === ")") {
      depth -= 1;
      if (depth === 0) {
        return index + 1;
      }
    }
    index += 1;
  }
  return text.length;
}
