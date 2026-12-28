function rootStyle(): CSSStyleDeclaration | undefined {
  if (typeof document === "undefined" || typeof getComputedStyle === "undefined") return undefined;
  return getComputedStyle(document.documentElement);
}

export function readColorToken(name: `--color-${string}`): string {
  return rootStyle()?.getPropertyValue(name).trim() ?? "";
}
