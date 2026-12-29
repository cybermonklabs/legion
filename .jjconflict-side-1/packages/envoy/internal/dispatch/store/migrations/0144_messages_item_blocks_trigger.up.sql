-- replaces: 0144_messages_item_blocks_trigger.up.sql sha256:4beca25108f0eef0ec429e9ea833f8d4ece48187f4002ffb4e4acdef6702263c
-- replaces: 0144_messages_item_blocks_trigger.up.sql sha256:71f40210b81bfbf583bdbc42d8c864cee70196899f80c452d5b305e56f26d353
-- replaces: 0144_messages_item_blocks_trigger.up.sql sha256:444edd008e260a04d294dd12d5c2b46ad01bbf07e424d4f37e9898a02864f005
-- replaces: 0144_messages_item_blocks_trigger.up.sql sha256:17c33b3c8538c4b52f9310b0b722044df16532fe2835464e7d10826ce92861e8
create trigger messages_item_blocks_owed after insert on messages
  for each row execute function item_blocks_owe('message');

insert into message_block_state (message_id, owed_at)
select id, now() from messages
on conflict do nothing;
