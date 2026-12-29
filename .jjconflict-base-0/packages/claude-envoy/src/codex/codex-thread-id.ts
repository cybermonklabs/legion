export function threadIdShape(id: string): boolean {
  return /^[0-9A-Za-z-]+$/.test(id)
}
