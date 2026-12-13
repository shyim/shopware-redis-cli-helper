package cmd

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// cleanupTestClient connects to a real Redis and skips if none is available.
// DB 15 is used so tests never touch application data.
func cleanupTestClient(t *testing.T) *redis.Client {
	t.Helper()

	url := os.Getenv("REDIS_URL")
	if url == "" {
		url = "redis://127.0.0.1:6379"
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		t.Fatalf("invalid REDIS_URL %q: %v", url, err)
	}
	opts.DB = 15

	client := redis.NewClient(opts)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		t.Skipf("skipping: no Redis available: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func seedTagSet(t *testing.T, client *redis.Client, ctx context.Context) (tagKey, alive, dead string) {
	t.Helper()

	prefix := fmt.Sprintf("qtest-%d", time.Now().UnixNano())
	tagKey = prefix + tagInfix + "product"
	alive = prefix + ":alive"
	dead = prefix + ":dead"

	t.Cleanup(func() {
		client.Del(context.Background(), tagKey, alive, dead)
	})

	if err := client.Set(ctx, alive, "value", 0).Err(); err != nil {
		t.Fatalf("seed alive key: %v", err)
	}
	if err := client.SAdd(ctx, tagKey, alive, dead).Err(); err != nil {
		t.Fatalf("seed tag set: %v", err)
	}
	return tagKey, alive, dead
}

// A key matched by the *\x01tags\x01* pattern that is not a Set must be
// skipped instead of aborting the batch with WRONGTYPE.
func TestProcessBatchSkipsNonSetKeys(t *testing.T) {
	client := cleanupTestClient(t)
	ctx := context.Background()

	tagKey, _, _ := seedTagSet(t, client, ctx)
	nonSetKey := fmt.Sprintf("qtest-%d%snot-a-set", time.Now().UnixNano(), tagInfix)
	t.Cleanup(func() { client.Del(context.Background(), nonSetKey) })
	if err := client.Set(ctx, nonSetKey, "plain string", 0).Err(); err != nil {
		t.Fatalf("seed non-set key: %v", err)
	}

	totals, err := processBatch(ctx, client, []string{tagKey, nonSetKey}, true)
	if err != nil {
		t.Fatalf("processBatch must skip non-set keys, got error: %v", err)
	}
	if totals.ProcessedKeys != 1 {
		t.Errorf("processed keys = %d, want 1", totals.ProcessedKeys)
	}
	if totals.RemovedMembers != 1 {
		t.Errorf("removed members = %d, want 1", totals.RemovedMembers)
	}
	if totals.DeletedKeys != 0 {
		t.Errorf("deleted keys = %d, want 0", totals.DeletedKeys)
	}

	members, err := client.SMembers(ctx, tagKey).Result()
	if err != nil {
		t.Fatalf("read tag set: %v", err)
	}
	if len(members) != 2 {
		t.Errorf("dry run modified tag set: got %d members, want 2", len(members))
	}
}

func TestProcessBatchApply(t *testing.T) {
	client := cleanupTestClient(t)
	ctx := context.Background()

	tagKey, alive, _ := seedTagSet(t, client, ctx)

	totals, err := processBatch(ctx, client, []string{tagKey}, false)
	if err != nil {
		t.Fatalf("processBatch: %v", err)
	}
	if totals.RemovedMembers != 1 || totals.DeletedKeys != 0 {
		t.Errorf("totals = %+v, want 1 removed / 0 deleted", totals)
	}

	members, err := client.SMembers(ctx, tagKey).Result()
	if err != nil {
		t.Fatalf("read tag set: %v", err)
	}
	if len(members) != 1 || members[0] != alive {
		t.Errorf("tag set = %v, want only alive member", members)
	}

	// Once the last member is gone the tag set itself must be deleted.
	if err := client.Del(ctx, alive).Err(); err != nil {
		t.Fatalf("delete alive key: %v", err)
	}
	totals, err = processBatch(ctx, client, []string{tagKey}, false)
	if err != nil {
		t.Fatalf("processBatch (empty run): %v", err)
	}
	if totals.RemovedMembers != 1 || totals.DeletedKeys != 1 {
		t.Errorf("totals = %+v, want 1 removed / 1 deleted", totals)
	}

	if n, err := client.Exists(ctx, tagKey).Result(); err != nil || n != 0 {
		t.Errorf("tag set still exists after cleanup (exists=%d, err=%v)", n, err)
	}
}
