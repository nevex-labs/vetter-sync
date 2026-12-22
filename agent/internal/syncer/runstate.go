package syncer

// RunRows son los totales de filas de una corrida.
type RunRows struct {
	Sent      int `json:"sent"`
	Confirmed int `json:"confirmed"`
	Changed   int `json:"changed"`
	Rejected  int `json:"rejected"`
}

// UpdateState es el último estado del auto-update.
type UpdateState struct {
	CheckedAt string `json:"checked_at,omitempty"`
	Outcome   string `json:"outcome,omitempty"`
	Target    string `json:"target,omitempty"`
	Attempts  int    `json:"attempts"`
	Pending   bool   `json:"pending"`
}

// GapState cuenta las corridas que no llegaron al Worker.
type GapState struct {
	Runs  int    `json:"runs"`
	From  string `json:"from,omitempty"`
	To    string `json:"to,omitempty"`
	Stage string `json:"stage,omitempty"`
}

// RunReport es el resumen de una corrida que viaja en el heartbeat.
type RunReport struct {
	StartedAt  string       `json:"started_at"`
	DurationMS int64        `json:"duration_ms"`
	Result     string       `json:"result"`
	Stage      string       `json:"stage,omitempty"`
	Revision   string       `json:"revision,omitempty"`
	Rows       RunRows      `json:"rows"`
	Outbox     int          `json:"outbox"`
	Error      string       `json:"error,omitempty"`
	Warnings   []string     `json:"warnings,omitempty"`
	Update     *UpdateState `json:"update,omitempty"`
	Gap        *GapState    `json:"gap,omitempty"`
	Delivered  bool         `json:"-"`
}
