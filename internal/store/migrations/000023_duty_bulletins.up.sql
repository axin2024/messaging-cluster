CREATE TABLE duty_bulletins (
    id BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
    channel_id BIGINT UNSIGNED NOT NULL,
    publisher BIGINT UNSIGNED NOT NULL,
    request_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    version INT UNSIGNED NOT NULL,
    withdrawn_at DATETIME(6),
    UNIQUE KEY publication_request(channel_id,publisher,request_key),
    KEY channel_page(channel_id,id),
    FOREIGN KEY(channel_id) REFERENCES shared_channels(id)
) ENGINE=InnoDB;

CREATE TABLE duty_bulletin_versions (
    bulletin_id BIGINT UNSIGNED NOT NULL,
    version INT UNSIGNED NOT NULL,
    channel_id BIGINT UNSIGNED NOT NULL,
    source_seq BIGINT UNSIGNED NOT NULL,
    request_hash BINARY(32) NOT NULL,
    deadline DATETIME(6) NOT NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    PRIMARY KEY(bulletin_id,version),
    KEY due_scan(deadline,bulletin_id),
    FOREIGN KEY(bulletin_id) REFERENCES duty_bulletins(id),
    FOREIGN KEY(channel_id,source_seq) REFERENCES shared_messages(channel_id,seq)
) ENGINE=InnoDB;

CREATE TABLE duty_recipients (
    bulletin_id BIGINT UNSIGNED NOT NULL,
    version INT UNSIGNED NOT NULL,
    app_id BIGINT UNSIGNED NOT NULL,
    user_id BIGINT UNSIGNED NOT NULL,
    grant_version BIGINT UNSIGNED NOT NULL,
    opened_at DATETIME(6),
    confirmed_at DATETIME(6),
    PRIMARY KEY(bulletin_id,version,app_id,user_id),
    KEY recipient_queue(app_id,user_id,bulletin_id,version),
    FOREIGN KEY(bulletin_id,version) REFERENCES duty_bulletin_versions(bulletin_id,version)
) ENGINE=InnoDB;

CREATE TABLE duty_deliveries (
    bulletin_id BIGINT UNSIGNED NOT NULL,
    version INT UNSIGNED NOT NULL,
    app_id BIGINT UNSIGNED NOT NULL,
    user_id BIGINT UNSIGNED NOT NULL,
    device_id BIGINT UNSIGNED NOT NULL,
    delivered_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    PRIMARY KEY(bulletin_id,version,app_id,user_id,device_id),
    FOREIGN KEY(bulletin_id,version,app_id,user_id) REFERENCES duty_recipients(bulletin_id,version,app_id,user_id)
) ENGINE=InnoDB;

CREATE TABLE duty_escalations (
    bulletin_id BIGINT UNSIGNED NOT NULL,
    version INT UNSIGNED NOT NULL,
    app_id BIGINT UNSIGNED NOT NULL,
    user_id BIGINT UNSIGNED NOT NULL,
    escalated_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    PRIMARY KEY(bulletin_id,version,app_id,user_id),
    FOREIGN KEY(bulletin_id,version,app_id,user_id) REFERENCES duty_recipients(bulletin_id,version,app_id,user_id)
) ENGINE=InnoDB;
