-- 20270101220351_claim_boot_tokens.up.sql — keep the boot tokens of replaced launches.
--
-- Each claim_boot_tokens row holds a previous launch's boot-token hash, its claim's token and
-- the generation that minted it. claims_archive_boot_token writes the row in the statement
-- that replaces the hash, whatever binary writes the claim. ClaimByPriorBootTokenHash reads
-- it so an older shim is still known as stale after the daemon restarts. The claim's deletion
-- takes its kept hashes with it.
--
-- A hash replaced before this migration ran is not kept: a shim of such a launch still reads
-- as an unknown token. The migration adds the table empty, its index, the write fence's two
-- triggers on it, the function and the trigger.
--
-- The way back, the paragraph below, run with every daemon sharing the database stopped, drops
-- the trigger, the function, the index and the table, in the reverse of the order this file
-- creates them, and deletes the version row, so a rollback leaves the schema of the release
-- before, which names none of them, and the roll forward creates them again, the table empty.
-- The hashes kept are lost with the table: after the roll forward, a shim of a launch replaced
-- before it reads as an unknown token, as one of a launch replaced before this migration ran.
--
-- begin;
-- drop trigger if exists claims_archive_boot_token on claims;
-- drop function if exists claims_archive_boot_token();
-- drop index if exists claim_boot_tokens_claim;
-- drop table if exists claim_boot_tokens;
-- delete from schema_version where version = 20270101220351;
-- commit;
create table claim_boot_tokens (
	boot_token_hash bytea primary key,
	claim_token text not null references claims(token) on delete cascade,
	generation bigint not null
);

create index claim_boot_tokens_claim on claim_boot_tokens (claim_token, generation);

create trigger claim_boot_tokens_tree_fence after insert or update or delete on claim_boot_tokens
	for each row execute function legion_tree_fence('claim', 'claim_token');
create trigger claim_boot_tokens_truncate_fence before truncate on claim_boot_tokens
	for each statement execute function legion_tree_fence();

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
