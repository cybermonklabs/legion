import {
  type CssDeclaration,
  declarationsWithTrailingComment,
  quotedEnd,
  ruleDeclarations,
} from "./css-source";

/**
 * Finds the colours a stylesheet writes by hand, for `styles-css-pin.test.ts`.
 *
 * Uses the shared declaration scanner and checks colour properties, custom properties and
 * paints in SVG data URIs. It checks six-digit hex and `rgb()` in other declarations too.
 * A data URI under `mask` or `mask-image` supplies mask alpha, so it is exempt.
 *
 * The notations are 3-, 4-, 6- and 8-digit hex, `%23`-escaped hex, `rgb()`, `rgba()`,
 * `hsl()`, `hsla()`, `oklch()`, `oklab()` and CSS named colours.
 */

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
  /** The colour exactly as written. */
  readonly literal: string;
  readonly notation: ColorNotation;
  /** The lowercased property of the declaration the colour sits in. */
  readonly property: string;
  /** 1-based line the declaration starts on. */
  readonly line: number;
  /**
   * The swatch name of the `literal; /* swatch-name *\/` comment following the declaration, or
   * `null` where there is none. A colour only takes the annotation when it ends its
   * declaration's value, so a colour buried in a longer value (an SVG attribute inside a data
   * URI included) is always unannotated and can never satisfy the pin.
   */
  readonly annotation: string | null;
}

/**
 * Properties that set a colour: CSS Color Module Level 4's `color`, the backgrounds, the border,
 * outline, text-decoration, column-rule, caret and accent colour properties (longhand and the
 * shorthands that can carry a colour), SVG's `fill`/`stroke`, and the two shadows.
 */
const COLOR_PROPERTY_PATTERN =
  /^(?:color|background(?:-color)?|border(?:-(?:top|right|bottom|left|block|inline|block-start|block-end|inline-start|inline-end))?(?:-color)?|outline(?:-color)?|text-decoration(?:-color)?|column-rule(?:-color)?|caret-color|accent-color|fill|stroke|box-shadow|text-shadow)$/;

/** A data URI under one of these paints a mask's alpha, not a colour (`styles.css`'s
 * task-checkbox tick). */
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

/** CSS Color Module Level 4's named colours, less `transparent` and `currentColor`, which name
 * no colour of the palette's own. */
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

/** The annotation a pinned literal carries, read from just past the declaration's `;`: a
 * Tailwind shade (`sky-600`) or a swatch the issue page names (`page-question-tint`). */
const ANNOTATION_PATTERN = /^([a-z]+(?:-[a-z0-9]+)+)(?:\s+at\s+[\d.]+%\s+alpha)?$/;

const HEX_DIGIT_PATTERN = /[0-9a-fA-F]/;
/** Read a whole value token, including the non-ASCII and escaped characters of an identifier. */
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
  /** Offset just past the colour in the text it was found in. */
  readonly end: number;
}

interface ValueContents {
  readonly colors: readonly FoundColor[];
  /** The text inside each `url(…)`, quotes included. */
  readonly urls: readonly string[];
}

/** RGB and six-digit hex can occur outside the listed colour properties, such as in gradients. */
function colorsForProperty(property: string, colors: readonly FoundColor[]): readonly FoundColor[] {
  return COLOR_PROPERTY_PATTERN.test(property) || property.startsWith("--")
    ? colors
    : colors.filter(({ notation }) => notation === "hex6" || notation === "rgb");
}

/** Finds colour literals in stylesheet declarations. Each SVG paint reports its containing line. */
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

/** The colours and the `url(…)` contents of one declaration value. A colour inside a `url(…)`
 * is not a value of its own, so the scan steps over the whole function. */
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
      while (end < text.length && HEX_DIGIT_PATTERN.test(text[end])) {
        end += 1;
      }
      const hex = NOTATION_BY_HEX_DIGITS[end - index - prefix];
      if (hex !== undefined && (end === text.length || !HASH_SUFFIX_PATTERN.test(text[end]))) {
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
          // Any other function (`var()`, `color-mix()`, `calc()`): its own name is no colour,
          // but a colour can sit among its arguments, so the scan walks into them.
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

/** SVG presentation attributes whose values set paint colours. */
const SVG_PAINT_PROPERTY = /^(?:color|fill|stroke|stop-color|flood-color|lighting-color)$/;

/** Finds paint colours in an SVG data URI, including its inline and embedded CSS. */
function readSvgColors(url: string): FoundColor[] {
  const data = /^data:image\/svg\+xml((?:;[^,]*)?),(.*)$/is.exec(
    url.trim().replace(/^["']|["']$/g, "")
  );
  if (data === null) return [];
  let svg: string;
  try {
    // Preserve the written `%23` notation and literal percentages such as SVG widths.
    const payload = decodeURIComponent(
      data[2].replace(/%(?![0-9a-fA-F]{2})/g, "%25").replace(/%23/g, "%2523")
    );
    svg = data[1].toLowerCase().endsWith(";base64")
      ? new TextDecoder().decode(Uint8Array.fromBase64(payload))
      : payload;
  } catch {
    // A payload that cannot be decoded as UTF-8 SVG has no paint attributes to read.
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

/** Offset just past the `)` matching the `(` at `open`. */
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
