package migrations

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/sqlitedialect"
	"github.com/uptrace/bun/driver/sqliteshim"
)

func TestSocialAccountsBackendMigrationDefaultsExistingRowsToNative(t *testing.T) {
	sqlDB, err := sql.Open(sqliteshim.ShimName, ":memory:")
	require.NoError(t, err)
	db := bun.NewDB(sqlDB, sqlitedialect.New())
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	ctx := context.Background()

	_, err = db.ExecContext(ctx, `CREATE TABLE social_accounts (id TEXT PRIMARY KEY)`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO social_accounts (id) VALUES ('account-1')`)
	require.NoError(t, err)

	raw, err := migrationFiles.ReadFile("112_social_accounts_backend.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(raw))
	require.NoError(t, err)

	var backend string
	require.NoError(t, db.NewSelect().Table("social_accounts").Column("backend").Where("id = ?", "account-1").Scan(ctx, &backend))
	require.Equal(t, "native", backend)
}
