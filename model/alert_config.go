package model

type AlertConfig struct {
	RowId                  uint   `json:"row_id" gorm:"primaryKey"`
	UserId                 uint   `json:"user_id" gorm:"default:0;not null;index"`
	ChannelId              uint   `json:"channel_id" gorm:"default:0;not null;index"` // FK -> AlertChannel.row_id
	Channel                string `json:"channel" gorm:"size:32;not null;default:''"` // 冗余，方便查询
	Name                   string `json:"name" gorm:"size:100;not null;default:''"`   // 规则名称
	OfflineMin             int    `json:"offline_min" gorm:"default:5"`
	Enabled                int    `json:"enabled" gorm:"default:1"`
	MonitorAll             int    `json:"monitor_all" gorm:"default:1"`
	ActiveDays             int    `json:"active_days" gorm:"default:30"`                   // 只监控最近 N 天内上线过的设备（1/3/10/15/30）
	MaxNotifyPerDay        int    `json:"max_notify_per_day" gorm:"default:3"`             // 同一设备每天最多推送次数（1/2/3）
	Recipients             string `json:"recipients" gorm:"size:500; not null;default:''"` // 接收人（SMTP 收件人邮箱，逗号分隔）；由发送配置决定
	LastNotifiedAt         int64  `json:"last_notified_at" gorm:"default:0"`
	NotifiedPeers          string `json:"notified_peers" gorm:"type:text"`           // JSON map (including number of notifications per device, weight, etc.)
	ConsecutiveTriggerDays int    `json:"consecutive_trigger_days" gorm:"default:0"` // The number of consecutive days that offline alarms are triggered
	LastTriggerDay         int    `json:"last_trigger_day" gorm:"default:0"`         // The date when the alarm was last triggered (YYYYMMDD), used for calculation of consecutive days
	CreatedAt              int64  `json:"created_at" gorm:"autoCreateTime"`          // Alarm creation timestamp, used to determine whether the offline event occurred before creation
}

func (AlertConfig) TableName() string {
	return "alert_configs"
}
