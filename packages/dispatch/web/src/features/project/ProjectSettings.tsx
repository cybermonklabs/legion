import { parseGitHubRepository } from "@legion/contracts/github-repository-names";
import { Property, PropertyGroup } from "@legion/design/compositions";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { api, apiErrorMessage } from "../../api/client";
import { legionDaemonQuery, projectDefaultAssigneesQuery, projectsQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import { PageTitle } from "../../components/PageHeader";
import { QueryError } from "../../components/QueryError";
import { useIsHuman } from "../../hooks/useIsHuman";
import { NOT_OWNER_NAME } from "../../theme/settings-classes";
import { borderDefault } from "../../theme/shell-classes";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { stoppedNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { ArchitectureRepositories } from "./ArchitectureRepositories";
import { legionAddressRefusal, trimmedLegionAddress } from "./legion-address";
import {
  AccessFields,
  AccessLists,
  type ProjectAccessView,
  useProjectAccess,
} from "./ProjectAccess";
import { useDefaultAssigneeWrite, useDefaultRepositoryWrite } from "./project-setting-writes";
import { PersonSetting, SettingNote, TextSetting, Unread } from "./setting-parts";

export function ProjectSettings({
  project,
  standalone = false,
}: {
  readonly project: string;
  readonly standalone?: boolean;
}): ReactNode {
  const view = useProjectAccess(project);
  useDocumentTitle(`${project} settings · Dispatch`, standalone && view.record !== undefined);
  if (view.missing) return <NotFoundPage />;
  return (
    <>
      {standalone ? <PageTitle className="mb-3">{`${project} settings`}</PageTitle> : null}
      <div className="grid items-start gap-x-8 gap-y-4 xl:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]">
        <div className="flex min-w-0 flex-col gap-3 xl:col-start-2 xl:row-start-1">
          <PropertyGroup title="Project">
            <AccessFields view={view} />
            <ReaderFailed view={view} />
            {standalone ? null : <LegionDaemon project={project} />}
          </PropertyGroup>
          {standalone ? null : (
            <div className={`border-t pt-2 ${borderDefault}`}>
              <PropertyGroup title="New issues">
                <DefaultAssignee project={project} />
                <DefaultRepository project={project} />
              </PropertyGroup>
            </div>
          )}
        </div>
        <div className="grid min-w-0 gap-4 xl:col-start-1 xl:row-start-1">
          <AccessLists view={view} />
          {standalone ? null : <ArchitectureRepositories project={project} />}
        </div>
      </div>
    </>
  );
}

function ReaderFailed({ view }: { readonly view: ProjectAccessView }): ReactNode {
  return view.reader.failed ? (
    <Property label="Your access" labelShown={false}>
      <QueryError
        message="Could not check what you may change here."
        onRetry={view.people.read.refetch}
        retryName="Retry checking what you may change here"
      />
    </Property>
  ) : null;
}

function DefaultAssignee({ project }: { readonly project: string }): ReactNode {
  const defaults = useQuery(projectDefaultAssigneesQuery());
  const write = useDefaultAssigneeWrite(project);
  const stored = defaults.data?.find((row) => row.project === project)?.assignee;
  const shown = write.shown?.value ?? stored;
  return (
    <Property label="Default assignee">
      {shown !== undefined || defaults.isSuccess ? (
        <PersonSetting label="Default assignee" onPick={write.submit} person={shown ?? ""} />
      ) : defaults.isError ? (
        <QueryError
          error={defaults.error}
          message="Could not load the default assignee."
          onRetry={() => defaults.refetch()}
          retryName="Retry loading the default assignee"
          retrying={defaults.isFetching}
        />
      ) : (
        <Unread>Loading…</Unread>
      )}
      <SettingNote>Gets each new issue and ask that names nobody else</SettingNote>
      {write.refusal === null ? null : (
        <QueryError message={write.refusal} onRetry={write.retry} retrying={write.pending} />
      )}
    </Property>
  );
}

function DefaultRepository({ project }: { readonly project: string }): ReactNode {
  const projects = useQuery(projectsQuery());
  const write = useDefaultRepositoryWrite(project);
  const stored = projects.data?.find(({ key }) => key === project)?.default_repo ?? null;
  const shown = write.shown === undefined ? stored : write.shown.value;
  return (
    <Property label="Default repository">
      <TextSetting
        label="Default repository"
        onSave={(typed) => write.submit(typed === "" ? null : typed)}
        pending={write.pending}
        placeholder="owner/name"
        refuse={(typed) =>
          parseGitHubRepository(typed) === undefined ? NOT_OWNER_NAME : undefined
        }
        value={shown ?? ""}
      />
      <SettingNote>For an issue that names no repository</SettingNote>
      {write.refusal === null ? null : (
        <QueryError message={write.refusal} onRetry={write.retry} retrying={write.pending} />
      )}
    </Property>
  );
}

function LegionDaemon({ project }: { readonly project: string }): ReactNode {
  const queryClient = useQueryClient();
  const human = useIsHuman();
  const query = legionDaemonQuery(project);
  const daemon = useQuery(query);
  const settled = () => void queryClient.invalidateQueries({ queryKey: query.queryKey });
  const save = useKeyedWrite({
    inline: true,
    label: (_address: string) => `${project}'s Legion daemon`,
    method: "PUT",
    onSettled: settled,
    onSuccess: (setting) => {
      if (setting !== null) replaceQueryData(queryClient, query.queryKey, setting);
    },
    write: (address, bounds) => api.putLegionDaemon(project, address, bounds),
  });
  const remove = useKeyedWrite({
    inline: true,
    label: (_address: "") => `${project}'s Legion daemon removed`,
    method: "DELETE",
    onSettled: settled,
    onSuccess: () => replaceQueryData(queryClient, query.queryKey, null),
    write: (_address, bounds) => api.deleteLegionDaemon(project, bounds),
  });
  const pending = save.isPending || remove.isPending;
  const failed = [
    {
      method: "PUT",
      what: "the Legion daemon",
      made: "saved",
      refused: "Couldn't save the Legion daemon.",
      write: save,
    },
    {
      method: "DELETE",
      what: "the removal of the Legion daemon",
      made: "made",
      refused: "Couldn't remove the Legion daemon.",
      write: remove,
    },
  ] as const;
  const stored = daemon.data?.state_url ?? "";
  return (
    <Property label="Legion daemon">
      {daemon.data === undefined ? (
        daemon.isError ? (
          <QueryError
            error={daemon.error}
            message="Could not load the Legion daemon."
            onRetry={() => daemon.refetch()}
            retryName="Retry loading the Legion daemon"
            retrying={daemon.isFetching}
          />
        ) : (
          <Unread>Loading…</Unread>
        )
      ) : (
        <TextSetting
          label="Legion daemon"
          mayEdit={human}
          onSave={(typed) => {
            save.reset();
            remove.reset();
            if (typed === "") remove.mutate("");
            else save.mutate(trimmedLegionAddress(typed));
          }}
          pending={pending}
          placeholder="https://host:port"
          refuse={legionAddressRefusal}
          value={save.isPending ? save.variables : remove.isPending ? "" : stored}
        />
      )}
      {failed.map(({ made, method, refused, what, write }) =>
        write.isError ? (
          <QueryError
            key={method}
            message={
              stoppedNote({ error: write.error, method }, what, made) ??
              apiErrorMessage(write.error, refused)
            }
            onRetry={write.retry}
            retrying={pending}
          />
        ) : null
      )}
    </Property>
  );
}
