package queue

import (
	"time"

	"uplarr/internal/models"
)

// AddTask queues a single file; tests only.
func (qm *QueueManager) AddTask(fileName string, config models.UploadRequest) error {
	return qm.AddTasks([]string{fileName}, config)
}

// SetShutdownGrace changes how long Shutdown waits before force-closing
// uploads; tests only.
func SetShutdownGrace(d time.Duration) (restore func()) {
	old := shutdownGrace
	shutdownGrace = d
	return func() { shutdownGrace = old }
}

// SetSaveDelay changes how long state saves are batched; tests only.
func SetSaveDelay(d time.Duration) (restore func()) {
	old := saveDelay
	saveDelay = d
	return func() { saveDelay = old }
}
