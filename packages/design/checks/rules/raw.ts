import ts from "typescript";
import { unprefixed } from "../css";
import { propertyKind } from "../properties";
import type { DesignRule } from "../rule";
import { bare } from "../typescript";

const NAMED_COLOURS = new Set(
  `aliceblue antiquewhite aqua aquamarine azure beige bisque black blanchedalmond blue blueviolet brown burlywood cadetblue chartreuse chocolate coral cornflowerblue cornsilk crimson cyan darkblue darkcyan darkgoldenrod darkgray darkgreen darkgrey darkkhaki darkmagenta darkolivegreen darkorange darkorchid darkred darksalmon darkseagreen darkslateblue darkslategray darkslategrey darkturquoise darkviolet deeppink deepskyblue dimgray dimgrey dodgerblue firebrick floralwhite forestgreen fuchsia gainsboro ghostwhite gold goldenrod gray green greenyellow grey honeydew hotpink indianred indigo ivory khaki lavender lavenderblush lawngreen lemonchiffon lightblue lightcoral lightcyan lightgoldenrodyellow lightgray lightgreen lightgrey lightpink lightsalmon lightseagreen lightskyblue lightslategray lightslategrey lightsteelblue lightyellow lime limegreen linen magenta maroon mediumaquamarine mediumblue mediumorchid mediumpurple mediumseagreen mediumslateblue mediumspringgreen mediumturquoise mediumvioletred midnightblue mintcream mistyrose moccasin navajowhite navy oldlace olive olivedrab orange orangered orchid palegoldenrod palegreen paleturquoise palevioletred papayawhip peachpuff peru pink plum powderblue purple rebeccapurple red rosybrown royalblue saddlebrown salmon sandybrown seagreen seashell sienna silver skyblue slateblue slategray slategrey snow springgreen steelblue tan teal thistle tomato turquoise violet wheat white whitesmoke yellow yellowgreen accentcolor accentcolortext activetext buttonborder buttonface buttontext canvas canvastext field fieldtext graytext highlight highlighttext linktext mark marktext selecteditem selecteditemtext visitedtext`.split(
    " "
  )
);

/** Properties whose values are names, where a word like `red` is not a colour. */
const NAME_VALUES = new Set([
  "font-family",
  "font",
  "content",
  "quotes",
  "animation-name",
  "grid-template-areas",
  "grid-area",
  "transition-property",
  "will-change",
  "counter-reset",
  "counter-increment",
  "list-style-type",
]);

/** Whether `value`, outside its quoted strings, writes a colour: a hex (a transparent `#0000` is
 *  none), a colour function, or, for a property whose value is no name, a named colour. */
function rawColour(property: string, value: string): boolean {
  const code = value.replace(/(["'])(?:\\.|(?!\1).)*\1/g, '""').replace(/#0{4}(0{4})?\b/g, "");
  if (/#[0-9a-f]{3,8}\b/i.test(code)) return true;
  if (
    /(?<![\w-])(rgba?|hsla?|hwb|lab|lch|oklab|oklch|color|light-dark|device-cmyk)\(/i.test(code)
  ) {
    return true;
  }
  if (NAME_VALUES.has(property)) return false;
  return [...code.matchAll(/(?<![\w-])([a-z]+)(?![\w(-])/gi)].some((match) =>
    NAMED_COLOURS.has((match[1] as string).toLowerCase())
  );
}

/** The SVG presentation attributes that paint, as JSX writes them. */
const PAINT_ATTRIBUTE =
  /^(fill|stroke|color|stopColor|stop-color|floodColor|flood-color|lightingColor|lighting-color)$/;
/** The canvas context's colour members. */
const CANVAS_COLOUR = /^(fillStyle|strokeStyle|shadowColor)$/;

/** A literal's text through a JSX expression or wrappers, as `fill="#fff"` and `fill={"#fff"}`
 *  write it; undefined for any other value. */
function literalOf(node: ts.Node | undefined): string | undefined {
  if (node === undefined) return undefined;
  if (ts.isJsxExpression(node)) return literalOf(node.expression);
  const inner = ts.isExpression(node) ? bare(node) : node;
  return ts.isStringLiteralLike(inner) ? inner.text : undefined;
}

const rule: DesignRule = {
  says: "a raw colour: use a theme token",
  // An image is read as a background image's value, so its named words count too.
  declaration: ({ property, value }) =>
    rawColour(
      propertyKind(unprefixed(property), value) === "an image" ? "background-image" : property,
      value
    ),
  // A colour a script writes where no class can reach it: an SVG paint attribute, or a colour of
  // a canvas, where the source shows it as a literal.
  script: (node) => {
    if (ts.isJsxAttribute(node) && PAINT_ATTRIBUTE.test(node.name.getText())) {
      const text = literalOf(node.initializer);
      return text !== undefined && rawColour("fill", text)
        ? [{ at: node, text: node.getText() }]
        : [];
    }
    if (
      ts.isBinaryExpression(node) &&
      node.operatorToken.kind === ts.SyntaxKind.EqualsToken &&
      ts.isPropertyAccessExpression(bare(node.left)) &&
      CANVAS_COLOUR.test((bare(node.left) as ts.PropertyAccessExpression).name.text)
    ) {
      const text = literalOf(node.right);
      return text !== undefined && rawColour("fill", text)
        ? [{ at: node, text: node.getText() }]
        : [];
    }
    return [];
  },
};

export default rule;
