-- 20270102030752_actor_owner_worker_pool.up.sql gives each actor owner record the WorkerPool of the last
-- worker its actor ran on, as the last lifecycle response that named a worker said it. The owner reads
-- no actor's state from Agent Substrate, so the record holds it: a rescue pod takes the placement of
-- that pool's worker class.
--
-- Run the transaction below with every daemon of the database stopped. It drops the worker pools. A
-- daemon of the earlier build then places a rescue pod by its one configured node pool. Deleting the
-- version lets the next upgrade add the column again.
--
-- begin;
-- alter table actor_owners drop column if exists worker_pool;
-- delete from schema_version where version = 20270102030752;
-- commit;
alter table actor_owners
    add column worker_pool text not null default '';
