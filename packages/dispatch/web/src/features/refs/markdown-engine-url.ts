/** The URL of the built chunk of the headless Markdown engine (`@legion/proof-editor/headless`),
 *  for a `<link rel="modulepreload">` that fetches it without running it (`main.tsx`). The build
 *  replaces this module (`markdownEngineUrl` in `vite.config.ts`); outside a build it is undefined,
 *  and nothing is preloaded. */
export const markdownEngineUrl: string | undefined = undefined;
