const COLOUR_PROPERTY =
  /(^|-)colou?r$|^(fill|stroke|background|background-image|outline|border|border-(top|right|bottom|left|block|inline|block-start|block-end|inline-start|inline-end|start|end|before|after)|border-image(-source)?|(column-|row-)?rule|text-decoration|text-stroke|color-scheme|filter|backdrop-filter)$|(^|-)text-emphasis$|shadow|gradient/;
const RADIUS_PROPERTY = /radius$/;
const SIZE_PROPERTY =
  /^(min-|max-)?(height|width|block-size|inline-size|logical-height|logical-width|size)$|^(zoom|aspect-ratio)$|^contain-intrinsic-(height|width|block-size|inline-size|size)$/;
const TYPE_PROPERTY = /^(font-size|font-weight|line-height|letter-spacing|text-transform)$/;
const SPACING_PROPERTY = /^(margin|padding)(-.+)?$|^(row-|column-)?gap$/;

/** What a CSS property, without its vendor prefix, sets that a rule governs, or undefined. A
 *  `content` is an image only when its value paints one; without a value it always is. */
export function propertyKind(property: string, value?: string): string | undefined {
  if (/^list-style(-image)?$/.test(property)) return "an image";
  if (property === "content") {
    return value === undefined || /gradient\(|image\(|url\(/.test(value) ? "an image" : undefined;
  }
  if (COLOUR_PROPERTY.test(property)) return "a colour";
  if (RADIUS_PROPERTY.test(property)) return "a corner";
  if (SIZE_PROPERTY.test(property)) return "a size";
  if (property === "z-index") return "a layer";
  if (TYPE_PROPERTY.test(property)) return "type";
  if (SPACING_PROPERTY.test(property)) return "spacing";
  if (property === "all") return "every property";
  return undefined;
}
