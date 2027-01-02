-- 20270101084002_search_queues_emptied.up.sql: the GIN indexes that stopped to queue their entries give up what their queue still held.
--
-- 20261231192801 to 20261231192805 turned fastupdate off and left each queue to the next vacuum of its table. Until then
-- each search reads the whole queue. This moves it into the index: some seconds on a cold one.
--
-- Locks: ROW EXCLUSIVE on each index, which holds back no read and no write of its table.
select gin_clean_pending_list('public.comments_search');
select gin_clean_pending_list('public.messages_search');
select gin_clean_pending_list('public.asks_search');
select gin_clean_pending_list('public.asks_open_approval_documents');
select gin_clean_pending_list('public.document_search_vector');
