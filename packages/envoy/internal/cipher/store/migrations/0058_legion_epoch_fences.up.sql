-- packages/envoy/internal/cipher/store/migrations/0058_legion_epoch_fences.up.sql
-- The Legion epoch fence (internal/cipher/epochfence). A Legion daemon leads a project at an
-- epoch, and each daemon write to the broker may carry it (the Legion-Epoch header). Each account,
-- the <namespace>/<name> of the daemon's Kubernetes ServiceAccount (epochfence.Account), keeps one
-- fence row for each project: the highest epoch it raised for that project (POST
-- /v1/legion-epoch/raise, epochfence.Raise). A write of a lower epoch is refused in the
-- transaction that would make it (epochfence.Check, which reads the row FOR SHARE); a raise moves
-- the row only upward, and in the transaction that moves it revokes the account's grants and ends
-- its pending requests of a lower epoch of that project (requests.Machine.RevokeBelow). An account
-- with no row for a project reads as epoch 0, and the check refuses an epoch above its row's, so
-- no write of an epoch commits before its account's first raise of that project.
--
-- legion_epoch_writes is one row for each write the airlock carries upstream under a grant of an
-- epoch, made before the write's first byte leaves: cut_by is the time the airlock cuts the write
-- by, which a renewal moves while the row's epoch is still the fence's, and answered marks a write
-- whose upstream answered. A raise waits for each row of a lower epoch to be answered or past its
-- cut, and deletes it. Its index serves that wait's read of an account's rows of a project below
-- an epoch.
--
-- requests.legion_project and legion_epoch are the project and epoch a request was made with, both
-- null for a request made with none, which the check below holds; the grant of a request carries
-- them through its request_id, so a raise reads the older epochs' grants by them.
--
-- It only adds: two tables no release before this one reads, two nullable columns with no default,
-- which rewrite no row, and a check every row the release before this one writes passes, since
-- that release writes neither column. So a previous release still serving the database while this
-- one rolls out reads and writes as it did (packages/envoy/AGENTS.md).
create table if not exists legion_epoch_fences (
  account text not null,
  project text not null,
  epoch bigint not null check (epoch > 0),
  raised_at timestamptz not null default now(),
  primary key (account, project)
);
create table if not exists legion_epoch_writes (
  id uuid primary key,
  account text not null,
  project text not null,
  epoch bigint not null,
  grant_id uuid not null references grants(id),
  cut_by timestamptz not null,
  answered boolean not null default false
);
create index if not exists legion_epoch_writes_epoch on legion_epoch_writes (account, project, epoch);
alter table requests
  add column legion_project text,
  add column legion_epoch bigint,
  add constraint requests_legion_epoch_whole check ((legion_project is null) = (legion_epoch is null));
