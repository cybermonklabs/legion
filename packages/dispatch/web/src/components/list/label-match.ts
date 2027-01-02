export function labelKey(label: string): string {
  return label.toLowerCase();
}

export function carriesEveryLabel(labels: readonly string[], picked: readonly string[]): boolean {
  const held = new Set(labels.map(labelKey));
  return picked.every((label) => held.has(labelKey(label)));
}
