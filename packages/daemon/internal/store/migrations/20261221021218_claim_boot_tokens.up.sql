-- 20261221021218_claim_boot_tokens.up.sql — keep the boot tokens of replaced launches.
--
-- Each claim_boot_tokens row holds a previous launch's boot-token hash, its claim's token and
-- the generation that minted it. claims_archive_boot_token writes the row in the statement
-- that replaces the hash, whatever binary writes the claim. ClaimByPriorBootTokenHash reads
-- it so an older shim is still known as stale after the daemon restarts. The claim's deletion
-- takes its kept hashes with it.
--
-- A hash replaced before this migration ran is not kept: a shim of such a launch still reads
-- as an unknown token. The migration adds the table empty, its index, the function and the
-- trigger.
--
-- This migration carries no way back. The release before names none of the table, index,
-- function or trigger, and its claim writes still fire the trigger. The trigger cannot fail a
-- claim write: generation is not null, the foreign key is the claim's own token, and the insert
-- is on conflict do nothing. Rolling back therefore needs no statement for this migration.
create table claim_boot_tokens (
	boot_token_hash bytea primary key,
	claim_token text not null references claims(token) on delete cascade,
	generation bigint not null
);

create index claim_boot_tokens_claim on claim_boot_tokens (claim_token, generation);

create function claims_archive_boot_token() returns trigger language plpgsql as $$
begin
	insert into claim_boot_tokens (boot_token_hash, claim_token, generation)
	values (old.boot_token_hash, old.token, old.generation)
	on conflict (boot_token_hash) do nothing;
	return null;
end $$;

create trigger claims_archive_boot_token after update of boot_token_hash on claims
	for each row
	when (old.boot_token_hash is distinct from new.boot_token_hash and length(old.boot_token_hash) > 0)
	execute function claims_archive_boot_token();
