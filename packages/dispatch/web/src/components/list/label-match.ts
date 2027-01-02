const OWN_FOLDS: Readonly<Record<number, number>> = { 0x131: 0x131, 0xfb05: 0xfb06 };

function onePoint(text: string): boolean {
  return Array.from(text).length === 1;
}

function foldedPoint(point: string): string {
  const own = OWN_FOLDS[point.codePointAt(0) ?? 0];
  if (own !== undefined) return String.fromCodePoint(own);
  const upper = point.toUpperCase();
  const lowered = upper.toLowerCase();
  if (onePoint(upper) && onePoint(lowered)) return lowered;
  const composed = point.normalize("NFC");
  if (composed !== point && onePoint(composed)) return foldedPoint(composed);
  const lower = point.toLowerCase();
  return onePoint(lower) ? lower : point;
}

export function labelKey(label: string): string {
  return Array.from(label, foldedPoint).join("");
}

export function carriesEveryLabel(labels: readonly string[], picked: readonly string[]): boolean {
  const held = new Set(labels.map(labelKey));
  return picked.every((label) => held.has(labelKey(label)));
}
