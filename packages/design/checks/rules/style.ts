import { unprefixed } from "../css";
import { propertyKind } from "../properties";
import type { DesignRule } from "../rule";

const STYLE_COLOUR_KEYS = new Set([
  "background",
  "backgroundImage",
  "fill",
  "stroke",
  "outline",
  "border",
  "borderTop",
  "borderRight",
  "borderBottom",
  "borderLeft",
  "borderBlock",
  "borderInline",
  "boxShadow",
  "textShadow",
  "filter",
]);

function governedKey(key: string): boolean {
  if (key.startsWith("--")) return true;
  const camel = key.replace(/-([a-z])/g, (_, letter: string) => letter.toUpperCase());
  return (
    /colou?r$|radius$|^(min|max)?(height|width|blockSize|inlineSize)$|^zIndex$|^(fontSize|fontWeight|lineHeight|letterSpacing|textTransform)$|^(margin|padding)|^(row|column)?gap$/i.test(
      camel
    ) || STYLE_COLOUR_KEYS.has(camel)
  );
}

const rule: DesignRule = {
  says: "a colour, a corner, a size, a layer, type or spacing that a style sets as a design value is out of the compile check's sight; use classes (a value measured from the page is not counted)",
  styleWrite: (key, sets, design) =>
    design &&
    typeof sets !== "string" &&
    (sets.some((property) => propertyKind(unprefixed(property)) !== undefined) || governedKey(key)),
};

export default rule;
