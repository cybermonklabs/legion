import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { App } from "./app";
import "./styles.css";

const element = document.getElementById("root");
if (!element) throw new Error("No app mount point.");
const client = new QueryClient({
  defaultOptions: { queries: { staleTime: 60_000, retry: false } },
});
createRoot(element).render(
  <StrictMode>
    <QueryClientProvider client={client}>
      <App />
    </QueryClientProvider>
  </StrictMode>
);
