import type { QueryClient } from "@tanstack/react-query";
import { act } from "@testing-library/react";

import { plainWrite } from "../features/writes/write-store";
import { writesOf } from "../features/writes/useWrites";

export const savePriority = (client: QueryClient) =>
  act(() =>
    writesOf(client).run({
      detail: null,
      inline: true,
      kind: plainWrite,
      label: "Priority",
      method: "PATCH",
      presentation: "indicator",
      write: async () => null,
    })
  );
