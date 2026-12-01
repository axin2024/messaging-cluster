CREATE TABLE shared_duty_shifts (
    id BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
    channel_id BIGINT UNSIGNED NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    app_id BIGINT UNSIGNED NOT NULL,
    desk_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    user_id BIGINT UNSIGNED NOT NULL,
    grant_version BIGINT UNSIGNED NOT NULL,
    zone VARCHAR(80) CHARACTER SET ascii NOT NULL,
    starts_at DATETIME(6) NOT NULL,
    ends_at DATETIME(6) NOT NULL,
    UNIQUE KEY desk_start(channel_id,app_id,desk_key,starts_at),
    KEY duty_window(channel_id,starts_at,ends_at),
    FOREIGN KEY(channel_id) REFERENCES shared_channels(id),
    FOREIGN KEY(tenant_id,app_id,user_id) REFERENCES users(tenant_id,app_id,id),
    CHECK(starts_at < ends_at)
) ENGINE=InnoDB;

CREATE TABLE shared_duty_delegations (
    id BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
    shift_id BIGINT UNSIGNED NOT NULL,
    user_id BIGINT UNSIGNED NOT NULL,
    grant_version BIGINT UNSIGNED NOT NULL,
    starts_at DATETIME(6) NOT NULL,
    ends_at DATETIME(6) NOT NULL,
    UNIQUE KEY shift_start(shift_id,starts_at),
    FOREIGN KEY(shift_id) REFERENCES shared_duty_shifts(id),
    CHECK(starts_at < ends_at)
) ENGINE=InnoDB;
