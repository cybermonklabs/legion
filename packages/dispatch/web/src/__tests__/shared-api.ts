import { type DispatchApiClient, api as page } from "../api/client";

/**
 * The page's shared client (`api` in `api/client.ts`), typed whole for a row that puts a stub in
 * place of one of its reads (`spyOn(api, "getIssue")`) or asks what one was called with. The
 * page holds it write-only (`WriteOnlyApiClient`) and reads only through the clients bound from
 * it - the one each query's fetch is handed (`readerOf`), and each `api.reading(…)` - which take
 * every member from it, so a stub put on it here answers all of them. A read made through it
 * directly is still refused before it is sent (`MissingReadContextError`), as the page's is.
 */
export const api = page as DispatchApiClient;

/** Connects the page's shared client to a real test client's transports and configuration.
 *  Methods stay on their original implementation, including `reading` and admission; restoring
 *  the instance's own properties gives the next row its original transports back. */
export function installSharedApiClient(client: DispatchApiClient): () => void {
  const before = Object.getOwnPropertyDescriptors(page);
  Object.defineProperties(page, Object.getOwnPropertyDescriptors(client));
  return () => {
    Object.defineProperties(page, before);
  };
}
