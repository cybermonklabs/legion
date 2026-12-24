export function witnessSourceCommit(): string | null {
  const source = process.env.DISPATCH_E2E_WITNESS_SOURCE_COMMIT;
  return source?.length === 40 && /^[0-9a-f]+$/.test(source) ? source : null;
}
