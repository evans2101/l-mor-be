# L’MOR API

API Go 1.24 dengan PostgreSQL. Jalankan stack lengkap dari [repo frontend](https://github.com/evans2101/l-mor) melalui `npm run docker:up`.

Untuk menjalankan Go secara terpisah, atur `DATABASE_URL`, `APP_ORIGIN`, dan `LMOR_DATA_KEY` (32 byte dalam hex). Pengaturan opsional meliputi `LISTEN_ADDR` (default :8080), `LMOR_SEED_STOCK` (default 0), serta `LMOR_ADMIN_EMAIL`, `LMOR_ADMIN_PASSWORD` dan `LMOR_ADMIN_TOTP` untuk akun superadmin. Password, kunci data, dan TOTP dapat dibaca melalui alternatif variabel berakhiran `_FILE`. Pertahankan kunci data saat memperbarui stack.

| Metode | Path | Akses |
| --- | --- | --- |
| GET | /api/health | Publik |
| GET | /api/shop/catalog, /api/shop/product?id=…, /api/shop/content | Publik |
| GET | /api/shop/account, /api/shop/basket | Sesi atau tamu |
| POST | /api/shop/register, /api/shop/login, /api/shop/logout, /api/shop/basket, /api/shop/partner | Pelanggan atau tamu |
| GET, POST | /api/shop/orders, /api/shop/checkout | Pelanggan |
| GET | /api/shop/admin-catalog, /api/shop/admin-orders, /api/shop/admin-audit, /api/shop/admin-media, /api/shop/admin-partners | Superadmin |
| POST | /api/shop/product, /api/shop/stock, /api/shop/order, /api/shop/admin-content, /api/shop/partner-status | Superadmin |
| POST | /api/admin-media | Superadmin, multipart `photo` |
| GET | /api/media/{id} | Publik |

Mutasi browser memakai origin yang sama dengan toko. Checkout mengambil harga dan stok dari PostgreSQL secara transaksional. Status pembayaran dikonfirmasi secara manual. Paket seed hanya dipakai selama setup awal.
