export const usesFakeEmbedder =
  process.env.DISPATCH_E2E_EMBEDDER === "fake" && !process.env.PLAYWRIGHT_BASE_URL;
