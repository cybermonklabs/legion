export async function settledWithin(settling: Promise<unknown>, ms: number): Promise<void> {
  const waited = Promise.withResolvers<void>();
  const timer = setTimeout(waited.resolve, ms);
  try {
    await Promise.race([settling.catch(() => undefined), waited.promise]);
  } finally {
    clearTimeout(timer);
  }
}
