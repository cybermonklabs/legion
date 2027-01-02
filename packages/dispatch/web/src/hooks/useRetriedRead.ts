import { useState } from "react";

export interface RetriedRead {
  readonly retry: () => Promise<void>;
  readonly retrying: boolean;
}

export function useRetriedRead(read: { readonly refetch: () => Promise<unknown> }): RetriedRead {
  const [retrying, setRetrying] = useState(false);
  return {
    retry: async () => {
      setRetrying(true);
      try {
        await read.refetch();
      } finally {
        setRetrying(false);
      }
    },
    retrying,
  };
}
