export const usesFakeBroker =
  process.env.DISPATCH_E2E_AGENT_SECRETS_URL === undefined && !process.env.PLAYWRIGHT_BASE_URL;
