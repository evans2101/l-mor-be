CREATE TABLE IF NOT EXISTS users (
  id text PRIMARY KEY, email text UNIQUE NOT NULL, name text NOT NULL, password text NOT NULL,
  role text NOT NULL CHECK(role IN ('enduser','superadmin')), enabled boolean NOT NULL DEFAULT true,
  otp_step bigint NOT NULL DEFAULT -1, created timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS sessions (
  token text PRIMARY KEY, user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE, expires timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS sessions_expiry ON sessions (expires);
CREATE TABLE IF NOT EXISTS limits (bucket text PRIMARY KEY, count int NOT NULL, expires timestamptz NOT NULL);
CREATE TABLE IF NOT EXISTS media (id text PRIMARY KEY, body bytea NOT NULL, mime text NOT NULL, created timestamptz NOT NULL DEFAULT now());
CREATE TABLE IF NOT EXISTS products (
  id text PRIMARY KEY, data jsonb NOT NULL, active boolean NOT NULL, revision int NOT NULL DEFAULT 1,
  created timestamptz NOT NULL DEFAULT now(), updated timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS inventory (
  product_id text NOT NULL REFERENCES products(id), color int NOT NULL CHECK(color BETWEEN 0 AND 9),
  size text NOT NULL CHECK(size IN ('XS','S','M','L','XL','XXL')),
  quantity int NOT NULL CHECK(quantity BETWEEN 0 AND 1000000), PRIMARY KEY(product_id,color,size)
);
CREATE TABLE IF NOT EXISTS baskets (
  id text PRIMARY KEY, user_id text UNIQUE REFERENCES users(id) ON DELETE CASCADE,
  expires timestamptz, CHECK ((user_id IS NULL) = (expires IS NOT NULL))
);
CREATE INDEX IF NOT EXISTS baskets_expiry ON baskets(expires) WHERE expires IS NOT NULL;
CREATE TABLE IF NOT EXISTS basket_items (
  basket text NOT NULL REFERENCES baskets(id) ON DELETE CASCADE,
  product text NOT NULL, color int NOT NULL, size text NOT NULL, qty int NOT NULL CHECK(qty BETWEEN 1 AND 20),
  PRIMARY KEY(basket,product,color,size), FOREIGN KEY(product,color,size) REFERENCES inventory(product_id,color,size)
);
CREATE TABLE IF NOT EXISTS favorites (
  basket text NOT NULL REFERENCES baskets(id) ON DELETE CASCADE, product text NOT NULL REFERENCES products(id),
  PRIMARY KEY(basket,product)
);
CREATE TABLE IF NOT EXISTS orders (
  id text PRIMARY KEY, user_id text NOT NULL REFERENCES users(id), request_id text NOT NULL, request_hash text NOT NULL,
  status text NOT NULL CHECK(status IN ('pending','confirmed','shipped','cancelled')),
  address bytea NOT NULL, lines jsonb NOT NULL, subtotal bigint NOT NULL, shipping bigint NOT NULL,
  total bigint NOT NULL, created timestamptz NOT NULL DEFAULT now(), UNIQUE(user_id,request_id)
);
CREATE INDEX IF NOT EXISTS orders_user_created ON orders(user_id,created DESC);
CREATE TABLE IF NOT EXISTS audit (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, actor text NOT NULL REFERENCES users(id), action text NOT NULL,
  target text NOT NULL, details jsonb NOT NULL, created timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS content (key text PRIMARY KEY, value jsonb NOT NULL, revision int NOT NULL DEFAULT 1);
CREATE TABLE IF NOT EXISTS partner_requests (
  id text PRIMARY KEY, program text NOT NULL, name text NOT NULL, email text NOT NULL, city text NOT NULL,
  channel text NOT NULL, status text NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','approved','rejected')),
  created timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE orders ADD COLUMN IF NOT EXISTS gross bigint;
ALTER TABLE orders ADD COLUMN IF NOT EXISTS unit_cost_total bigint;
ALTER TABLE orders ADD COLUMN IF NOT EXISTS recognized_at timestamptz;
CREATE INDEX IF NOT EXISTS orders_finance_date ON orders ((COALESCE(recognized_at,created)))
 WHERE status IN ('confirmed','shipped');

CREATE TABLE IF NOT EXISTS finance_expenses (
 id text PRIMARY KEY, occurred date NOT NULL,
 category text NOT NULL CHECK(category IN ('logistics','platform','marketing','payroll','rent','supplies','tax','other')),
 description text NOT NULL, amount bigint NOT NULL CHECK(amount BETWEEN 1 AND 1000000000000),
 actor text NOT NULL REFERENCES users(id), created timestamptz NOT NULL DEFAULT now(),
 voided timestamptz, void_reason text
);
CREATE INDEX IF NOT EXISTS finance_expenses_date ON finance_expenses(occurred,id);

ALTER TABLE users ADD COLUMN IF NOT EXISTS phone_encrypted bytea;
ALTER TABLE users ADD COLUMN IF NOT EXISTS loyalty_balance bigint NOT NULL DEFAULT 0;
CREATE TABLE IF NOT EXISTS customer_addresses (
 id text PRIMARY KEY, user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 body bytea NOT NULL, is_default boolean NOT NULL DEFAULT false, created timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS customer_addresses_user ON customer_addresses(user_id, created DESC);
CREATE UNIQUE INDEX IF NOT EXISTS customer_addresses_default ON customer_addresses(user_id) WHERE is_default;
CREATE TABLE IF NOT EXISTS payment_images (
 id text PRIMARY KEY, body bytea NOT NULL, created timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS payment_config (
 singleton boolean PRIMARY KEY CHECK (singleton), image_id text NOT NULL REFERENCES payment_images(id)
);
ALTER TABLE orders ADD COLUMN IF NOT EXISTS payment_image_id text REFERENCES payment_images(id);
ALTER TABLE orders ADD COLUMN IF NOT EXISTS buyer_confirmed_at timestamptz;
ALTER TABLE orders ADD COLUMN IF NOT EXISTS points_used bigint NOT NULL DEFAULT 0;
ALTER TABLE orders ADD COLUMN IF NOT EXISTS points_earned bigint NOT NULL DEFAULT 0;
CREATE TABLE IF NOT EXISTS loyalty_entries (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 user_id text NOT NULL REFERENCES users(id), order_id text NOT NULL REFERENCES orders(id),
 action text NOT NULL CHECK(action IN ('redeem','earn','return','reverse')),
 amount bigint NOT NULL CHECK(amount <> 0), created timestamptz NOT NULL DEFAULT now(),
 UNIQUE(order_id, action)
);
CREATE INDEX IF NOT EXISTS loyalty_entries_user ON loyalty_entries(user_id,id DESC);
