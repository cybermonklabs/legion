-- replaces: 0138_pending_delivery_indexes.up.sql sha256:49b67704beafe1c4fc706b64d4202850fca403a0c1b3d47f84090ed47dd43e82
-- replaces: 0138_pending_delivery_indexes.up.sql sha256:2855433f8e3422eb5439a07082b4f24a93155f077a85c77519a301fcb5887806
-- replaces: 0138_pending_delivery_indexes.up.sql sha256:2ff75246b39b57c1f2cd36b4240b749a97b29fee973f10b58ad44b5b1f4003b3
create index message_deliveries_pending on message_deliveries (created_at) where state = 'pending';
create index comment_deliveries_pending on comment_deliveries (created_at) where state = 'pending';
