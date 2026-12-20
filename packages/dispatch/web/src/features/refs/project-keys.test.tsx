import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import type { ReactNode } from "react";

import { projectsQuery } from "../../api/queries";
import type { Project } from "../../api/types";
import { useProjectKeys } from "./project-keys";

function project(key: string, openIssues = 0): Project {
  return { key, name: key, open_issues: openIssues } as unknown as Project;
}

// Every body on a page reads which keys are projects, to know which words to ask about: a long
// thread draws hundreds of them. A read of the project list that changes no key - a project's
// counts, its settings - draws none of them again; one that adds a project draws them all, since
// a word of the new project's key may now name an issue.
test("a read of the project list that changes no project key draws no reader of the keys again", () => {
  const client = new QueryClient();
  client.setQueryData(projectsQuery().queryKey, [project("CORE"), project("OPS")]);
  const drawn: string[] = [];
  function Body(): ReactNode {
    drawn.push([...(useProjectKeys() ?? [])].join(","));
    return null;
  }
  const view = render(
    <QueryClientProvider client={client}>
      <Body />
    </QueryClientProvider>
  );
  try {
    act(() => {
      client.setQueryData(projectsQuery().queryKey, [project("CORE", 3), project("OPS")]);
    });
    expect(drawn).toEqual(["CORE,OPS"]);
    act(() => {
      client.setQueryData(projectsQuery().queryKey, [
        project("CORE", 3),
        project("OPS"),
        project("NEW"),
      ]);
    });
    expect(drawn).toEqual(["CORE,OPS", "CORE,OPS,NEW"]);
  } finally {
    view.unmount();
    client.clear();
  }
});
