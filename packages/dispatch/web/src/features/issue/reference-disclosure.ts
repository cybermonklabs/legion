import { createContext } from "react";

// Both readers keep the disclosure state under the same browser history entry.
export const ReferenceDisclosure = createContext<{
  open: boolean;
  toggle: () => void;
} | null>(null);
