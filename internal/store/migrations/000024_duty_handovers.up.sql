CREATE TABLE duty_handovers (
    id BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
    channel_id BIGINT UNSIGNED NOT NULL,
    from_user BIGINT UNSIGNED NOT NULL,
    from_app BIGINT UNSIGNED NOT NULL,
    from_grant BIGINT UNSIGNED NOT NULL,
    to_user BIGINT UNSIGNED NOT NULL,
    to_app BIGINT UNSIGNED NOT NULL,
    to_grant BIGINT UNSIGNED NOT NULL,
    request_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    selection JSON NOT NULL,
    revision INT UNSIGNED NOT NULL DEFAULT 1,
    snapshot JSON NOT NULL,
    state ENUM('draft','sent','accepted') NOT NULL DEFAULT 'draft',
    UNIQUE KEY sender_request(channel_id,from_user,request_key),
    KEY inbox(channel_id,to_user,id),
    FOREIGN KEY(channel_id) REFERENCES shared_channels(id)
) ENGINE=InnoDB;

CREATE TABLE duty_handover_signatures (
    handover_id BIGINT UNSIGNED NOT NULL,
    revision INT UNSIGNED NOT NULL,
    action ENUM('sent','accepted') NOT NULL,
    user_id BIGINT UNSIGNED NOT NULL,
    device_id BIGINT UNSIGNED NOT NULL,
    signed_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    snapshot_hash CHAR(64) CHARACTER SET ascii NOT NULL,
    PRIMARY KEY(handover_id,revision,action),
    FOREIGN KEY(handover_id) REFERENCES duty_handovers(id)
) ENGINE=InnoDB;
