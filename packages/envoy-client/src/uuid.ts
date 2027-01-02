const canonicalUUIDPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const compactUUIDPattern = /^[0-9a-f]{32}$/i;

export function normalizeUUID(value: string): string | undefined {
  let compact = value;
  if (value.slice(0, 9).toLowerCase() === "urn:uuid:") {
    compact = value.slice(9);
  } else if (value.length === 38 && value.startsWith("{") && value.endsWith("}")) {
    compact = value.slice(1, -1);
  }
  if (canonicalUUIDPattern.test(compact)) compact = compact.replaceAll("-", "");
  if (!compactUUIDPattern.test(compact)) return undefined;
  return `${compact.slice(0, 8)}-${compact.slice(8, 12)}-${compact.slice(12, 16)}-${compact.slice(16, 20)}-${compact.slice(20)}`.toLowerCase();
}
