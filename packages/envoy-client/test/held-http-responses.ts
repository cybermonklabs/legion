import { afterEach } from "bun:test";

export function useHeldHttpResponses(): () => Promise<Response> {
  const held: (() => void)[] = [];
  afterEach(() => {
    for (const release of held.splice(0)) release();
  });
  return () => {
    const { promise, resolve } = Promise.withResolvers<Response>();
    held.push(() => resolve(new Response(null, { status: 499 })));
    return promise;
  };
}
