-- 20261208222018_browser_principals.up.sql
--
-- The browser principal: the immutable account a verified browser sign-in named, which a linked
-- GitHub account belongs to, recorded apart from the email membership people keeps.
--
-- people.signin_epoch counts the writes of people.signed_in_at. The trigger below adds one to it on
-- every UPDATE that names signed_in_at or signin_epoch, whatever value the statement writes, an equal
-- timestamp included, so no writer sets it or moves it back. Both builds' sign-ins write
-- signed_in_at (PgPeopleStore.SignIn's upsert and SignInSubject's update, before and after this
-- release), so a sign-in of the release before, which knows nothing of principals, still moves the
-- epoch: that is how a later read tells that the address signed in since a principal was bound,
-- where a comparison of timestamps could not (two sign-ins can write one value). An insert leaves it
-- at its default, 0, and fires nothing. The epoch names no account: nothing reads an issuer or a
-- subject from it.
--
-- browser_principals holds one row for each address a verified sign-in of this release bound:
--   email         the person, people's key; the row goes with its people row.
--   issuer        the sign-in issuer that verified the account, in its canonical spelling
--                 (oidc.CanonicalIssuer), or Identity-Aware Proxy's.
--   subject       the account's subject at that issuer, its `sub`.
--   run           the browser binding's run, which each principal cookie of the address carries.
--                 A verified sign-in keeps it only when the row's signin_epoch is the epoch people
--                 held before that sign-in and the sign-in names the same issuer and subject, so
--                 the same account signs in on another browser beside the first; any other sign-in
--                 draws a new one, so a cookie of an earlier binding never binds again.
--   signin_epoch  people.signin_epoch as the verified sign-in that bound the row left it. A cookie
--                 binds a principal only while this equals people's own: a sign-in of the release
--                 before moves people's epoch and not this one, and leaves the address no principal
--                 until a verified sign-in binds one again.
--   bound_at      when that sign-in bound it.
-- The verified sign-in takes people's row `for update`, then user_sessions where it ends a
-- replaced account's sessions, then this row `for update`, and writes people's sign-in, its new
-- epoch and this row in one transaction (PgPeopleStore.SignInPrincipal). people.sub, the Workspace
-- account the domain rule records, is left as it was.
--
-- Expand only. The release before reads and writes people as it did: it names its columns, so the
-- new column, with its constant default, changes none of its reads, and its sign-ins move the
-- epoch through the trigger. It neither reads nor writes browser_principals. The column takes
-- ACCESS EXCLUSIVE on people for its catalog write, and the trigger and the foreign key SHARE ROW
-- EXCLUSIVE, each for the moment of this transaction; no row is rewritten. Rolling back past this
-- release is an image rollback alone: the release before ignores the column, the trigger and the
-- table.
alter table people add column signin_epoch bigint not null default 0;

create function people_signin_epoch_advance() returns trigger language plpgsql as $$
begin
  new.signin_epoch := old.signin_epoch + 1;
  return new;
end $$;

create trigger people_signin_epoch_advance before update of signed_in_at, signin_epoch on people
  for each row execute function people_signin_epoch_advance();

create table browser_principals (
  email text primary key references people(email) on delete cascade,
  issuer text not null check (issuer <> ''),
  subject text not null check (subject <> ''),
  run uuid not null,
  signin_epoch bigint not null,
  bound_at timestamptz not null default now()
);
