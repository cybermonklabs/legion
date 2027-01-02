export const IS_MAC = typeof navigator !== "undefined" && navigator.userAgent.includes("Mac");

type KeyGlyphs = Readonly<Record<string, string>>;

const KEY_GLYPHS: { readonly mac: KeyGlyphs; readonly other: KeyGlyphs } = {
  mac: {
    $mod: "⌘",
    Alt: "⌥",
    ArrowDown: "↓",
    ArrowLeft: "←",
    ArrowRight: "→",
    ArrowUp: "↑",
    Control: "⌃",
    Ctrl: "⌃",
    Escape: "Esc",
    Meta: "⌘",
    Shift: "⇧",
  },
  other: {
    $mod: "Ctrl",
    Alt: "Alt",
    ArrowDown: "↓",
    ArrowLeft: "←",
    ArrowRight: "→",
    ArrowUp: "↑",
    Control: "Ctrl",
    Ctrl: "Ctrl",
    Escape: "Esc",
    Meta: "Meta",
    Shift: "Shift",
  },
};

export function stepsOf(keys: string): string[] {
  return keys.trim().split(/\s+/);
}

export function keyTokens(
  keys: string,
  isMac: boolean = IS_MAC
): { key: string; parts: string[]; token: string }[] {
  const glyphs = isMac ? KEY_GLYPHS.mac : KEY_GLYPHS.other;
  return stepsOf(keys).map((combo, position) => {
    const parts = combo.split("+").map((part) => glyphs[part] ?? part);
    return { key: `${position}:${combo}`, parts, token: parts.join("+") };
  });
}

export function keyText(keys: string, isMac: boolean = IS_MAC): string {
  return keyTokens(keys, isMac)
    .map(({ token }) => token)
    .join(" ");
}

export function listed(words: readonly string[], conjunction: "and" | "or"): string {
  return words.length < 2
    ? words.join("")
    : `${words.slice(0, -1).join(", ")} ${conjunction} ${words[words.length - 1]}`;
}
