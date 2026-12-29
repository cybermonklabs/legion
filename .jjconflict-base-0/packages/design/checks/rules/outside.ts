import { unprefixed, varNames } from "../css";
import { propertyKind } from "../properties";
import type { DesignRule } from "../rule";

const rule: DesignRule = {
  says: "a colour outside the theme's tokens: name a token the theme or the app's stylesheet declares",
  declaration: ({ property, value }, { names }) => {
    const kind = propertyKind(unprefixed(property), value);
    return (
      (kind === "a colour" || kind === "an image") &&
      varNames(value).some((name) => !name.startsWith("--tw-") && !names.has(name))
    );
  },
};

export default rule;
